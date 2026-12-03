package driver

import (
	"context"
	"slices"

	"github.com/container-storage-interface/spec/lib/go/csi"
	"github.com/linode/linodego/v2"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"k8s.io/klog/v2"

	linodeclient "github.com/linode/linode-filestorage-csi-driver/pkg/linode-client"
	"github.com/linode/linode-filestorage-csi-driver/pkg/util"
)

type ControllerServer struct {
	driver      *LinodeDriver
	client      linodeclient.LinodeClient
	volumeLocks *util.VolumeLocks
	csi.UnimplementedControllerServer
}

func NewControllerServer(ctx context.Context, driver *LinodeDriver, client linodeclient.LinodeClient, volumeLocks *util.VolumeLocks) (*ControllerServer, error) {
	klog.V(4).InfoS("creating controller server")
	if driver == nil {
		return nil, errNilDriver
	}
	if client == nil {
		return nil, errLinodeClientNotFound
	}
	return &ControllerServer{
		driver:      driver,
		client:      client,
		volumeLocks: volumeLocks,
	}, nil
}

func (s *ControllerServer) CreateVolume(ctx context.Context, req *csi.CreateVolumeRequest) (*csi.CreateVolumeResponse, error) {
	klog.V(4).InfoS("handling controller rpc", "method", "CreateVolume")

	if req.GetName() == "" {
		return nil, errNoVolumeName
	}
	if err := validateCreateVolumeCapabilities(req.GetVolumeCapabilities()); err != nil {
		return nil, err
	}
	snapshot, err := parseSnapshotContentSource(req.GetVolumeContentSource())
	if err != nil {
		return nil, err
	}
	if snapshot != nil {
		// TODO: Remove this block and uncomment the snapshot restore logic when supported.
		return nil, status.Error(codes.Unimplemented, "snapshot-based volume creation is temporarily unavailable")
	}

	params, err := parseCreateVolumeParameters(req.GetParameters())
	if err != nil {
		return nil, err
	}
	params.region, err = s.driver.metadata.Region(ctx)
	if err != nil {
		if ctxErr := rpcContextError(ctx, err); ctxErr != nil {
			return nil, status.Errorf(status.FromContextError(ctxErr).Code(), "resolve region: %v", err)
		}
		return nil, status.Errorf(codes.FailedPrecondition, "resolve region: %v", err)
	}

	space, err := s.resolveSpace(ctx, &params)
	if err != nil {
		return nil, err
	}
	spacePolicy, err := s.getSpaceAccessPolicy(ctx, space.ID)
	if err != nil {
		return nil, err
	}
	label := truncateNFSLabelToMaxBytes(normalizeLabel(req.GetName()))

	existing, found, err := s.findExistingFilesystem(ctx, space.ID, label, params.region)
	if err != nil {
		return nil, err
	}
	capacityBytes := requestedCapacityBytes(req.GetCapacityRange())

	if found {
		return s.handleExistingFilesystem(ctx, existing, &params, spacePolicy, req.GetCapacityRange(), snapshot)
	}

	// TODO: Remove the Unimplemented error above and uncomment this block when snapshot restore is supported.
	// if snapshot != nil {
	// 	// Snapshot restores target the cluster's region. Source-region validation is
	// 	// deferred until cross-region CSI behavior is explicitly defined.
	// 	return s.restoreFromSnapshot(ctx, label, *snapshot, space.ID, spacePolicy, &params, capacityBytes)
	// }

	createOptions := linodego.NFSFilesystemCreateOptions{
		Label:            label,
		Region:           params.region,
		MaxCapacityBytes: new(capacityBytes),
		ProtocolVersions: new([]linodego.NFSProtocolVersion{linodego.NFSProtocolVersionV4}),
	}
	if params.tags != nil {
		createOptions.Tags = new(params.tags)
	}
	filesystem, err := s.client.CreateNFSFilesystem(ctx, space.ID, createOptions)
	if err != nil {
		return nil, linodeError(ctx, err, "create NFS filesystem")
	}
	filesystem, err = s.client.WaitForNFSFilesystemStatus(ctx, filesystem.SpaceID, filesystem.ID, linodego.NFSFilesystemStatusActive)
	if err != nil {
		return nil, linodeError(ctx, err, "wait for NFS filesystem active")
	}

	volume, err := s.finalizeFilesystemVolume(ctx, filesystem, &params, spacePolicy)
	if err != nil {
		return nil, err
	}

	return &csi.CreateVolumeResponse{Volume: volume}, nil
}

func (s *ControllerServer) DeleteVolume(ctx context.Context, req *csi.DeleteVolumeRequest) (*csi.DeleteVolumeResponse, error) {
	klog.V(4).InfoS("handling controller rpc", "method", "DeleteVolume")

	if req.GetVolumeId() == "" {
		return nil, errNoVolumeID
	}
	handle, err := parseVolumeHandle(req.GetVolumeId())
	if err != nil {
		// CSI requires deletion of an unknown volume to succeed.
		//nolint:nilerr // A malformed non-empty handle is an unknown volume.
		return &csi.DeleteVolumeResponse{}, nil
	}

	if err := s.client.DeleteNFSFilesystem(ctx, handle.spaceID, handle.filesystemID); err != nil {
		if linodego.IsNotFound(err) {
			return &csi.DeleteVolumeResponse{}, nil
		}
		return nil, linodeError(ctx, err, "delete NFS filesystem")
	}

	return &csi.DeleteVolumeResponse{}, nil
}

func (s *ControllerServer) ControllerPublishVolume(ctx context.Context, req *csi.ControllerPublishVolumeRequest) (*csi.ControllerPublishVolumeResponse, error) {
	klog.V(4).InfoS("handling controller rpc", "method", "ControllerPublishVolume")

	if req.GetVolumeId() == "" {
		return nil, errNoVolumeID
	}
	if req.GetNodeId() == "" {
		return nil, status.Error(codes.InvalidArgument, "node id is required")
	}
	if supported, message := volumeCapabilitySupported(req.GetVolumeCapability()); !supported {
		return nil, status.Error(codes.InvalidArgument, message)
	}

	volumeID := req.GetVolumeId()
	if acquired := s.volumeLocks.TryAcquire(volumeID); !acquired {
		return nil, status.Errorf(codes.Aborted, util.VolumeOperationAlreadyExistsFmt, volumeID)
	}
	defer s.volumeLocks.Release(volumeID)

	handle, linodeID, policy, err := s.getFilesystemPolicyForVolumeAndNode(ctx, req.GetVolumeId(), req.GetNodeId())
	if err != nil {
		if status.Code(err) == codes.InvalidArgument {
			return nil, err
		}
		return nil, linodeError(ctx, err, "get NFS filesystem access policy")
	}
	linodeIDs := filesystemPolicyLinodeIDs(policy)
	if slices.Contains(linodeIDs, linodeID) {
		if policy.Enabled && !policy.Inherit {
			return &csi.ControllerPublishVolumeResponse{}, nil
		}
	} else {
		linodeIDs = append(linodeIDs, linodeID)
	}

	options := filesystemPolicyUpdate(true, new(false), linodeIDs, policy.SquashPolicy, policy.Protocols)
	if _, err := s.client.UpdateNFSFilesystemAccessPolicy(ctx, handle.spaceID, handle.filesystemID, options); err != nil {
		return nil, linodeError(ctx, err, "update NFS filesystem access policy")
	}
	if _, err := s.client.WaitForNFSFilesystemAccessPolicyStatus(ctx, handle.spaceID, handle.filesystemID, linodego.NFSAccessPolicyStatusActive); err != nil {
		return nil, linodeError(ctx, err, "wait for NFS filesystem access policy active")
	}

	return &csi.ControllerPublishVolumeResponse{}, nil
}

func (s *ControllerServer) ControllerUnpublishVolume(ctx context.Context, req *csi.ControllerUnpublishVolumeRequest) (*csi.ControllerUnpublishVolumeResponse, error) {
	klog.V(4).InfoS("handling controller rpc", "method", "ControllerUnpublishVolume")

	if req.GetVolumeId() == "" {
		return nil, errNoVolumeID
	}
	if req.GetNodeId() == "" {
		return &csi.ControllerUnpublishVolumeResponse{}, nil
	}

	volumeID := req.GetVolumeId()
	if acquired := s.volumeLocks.TryAcquire(volumeID); !acquired {
		return nil, status.Errorf(codes.Aborted, util.VolumeOperationAlreadyExistsFmt, volumeID)
	}
	defer s.volumeLocks.Release(volumeID)

	handle, linodeID, policy, err := s.getFilesystemPolicyForVolumeAndNode(ctx, req.GetVolumeId(), req.GetNodeId())
	if err != nil {
		if linodego.IsNotFound(err) {
			return &csi.ControllerUnpublishVolumeResponse{}, nil
		}
		if status.Code(err) == codes.InvalidArgument {
			return nil, err
		}
		return nil, linodeError(ctx, err, "get NFS filesystem access policy")
	}

	linodeIDs := filesystemPolicyLinodeIDs(policy)
	if !slices.Contains(linodeIDs, linodeID) {
		return &csi.ControllerUnpublishVolumeResponse{}, nil
	}

	updatedIDs := slices.DeleteFunc(linodeIDs, func(existing int) bool {
		return existing == linodeID
	})
	var inherit *bool
	if policy.Enabled && len(updatedIDs) == 0 {
		// The API requires inheritance for an enabled policy with no Linode IDs.
		inherit = new(true)
	}
	options := filesystemPolicyUpdate(policy.Enabled, inherit, updatedIDs, policy.SquashPolicy, policy.Protocols)
	if _, err := s.client.UpdateNFSFilesystemAccessPolicy(ctx, handle.spaceID, handle.filesystemID, options); err != nil {
		return nil, linodeError(ctx, err, "update NFS filesystem access policy")
	}
	if _, err := s.client.WaitForNFSFilesystemAccessPolicyStatus(ctx, handle.spaceID, handle.filesystemID, linodego.NFSAccessPolicyStatusActive); err != nil {
		return nil, linodeError(ctx, err, "wait for NFS filesystem access policy active")
	}

	return &csi.ControllerUnpublishVolumeResponse{}, nil
}

func (s *ControllerServer) ValidateVolumeCapabilities(ctx context.Context, req *csi.ValidateVolumeCapabilitiesRequest) (*csi.ValidateVolumeCapabilitiesResponse, error) {
	klog.V(4).InfoS("handling controller rpc", "method", "ValidateVolumeCapabilities")

	if req.GetVolumeId() == "" {
		return nil, errNoVolumeID
	}
	handle, err := parseVolumeHandle(req.GetVolumeId())
	if err != nil {
		return nil, errNotFound("volume not found")
	}
	if len(req.GetVolumeCapabilities()) == 0 {
		return nil, errNoVolumeCapabilities
	}

	for _, capability := range req.GetVolumeCapabilities() {
		if supported, message := volumeCapabilitySupported(capability); !supported {
			return &csi.ValidateVolumeCapabilitiesResponse{Message: message}, nil
		}
	}

	filesystem, err := s.client.GetNFSFilesystemInSpace(ctx, handle.spaceID, handle.filesystemID)
	if err != nil {
		return nil, linodeError(ctx, err, "get NFS filesystem")
	}
	if err := validateFilesystemMountTarget(filesystem); err != nil {
		return nil, err
	}

	return &csi.ValidateVolumeCapabilitiesResponse{
		Confirmed: &csi.ValidateVolumeCapabilitiesResponse_Confirmed{
			VolumeContext:      volumeContext(filesystem, ""),
			VolumeCapabilities: req.GetVolumeCapabilities(),
		},
	}, nil
}

func (s *ControllerServer) ControllerGetCapabilities(ctx context.Context, req *csi.ControllerGetCapabilitiesRequest) (*csi.ControllerGetCapabilitiesResponse, error) {
	klog.V(4).InfoS("handling controller rpc", "method", "ControllerGetCapabilities")

	return &csi.ControllerGetCapabilitiesResponse{Capabilities: s.driver.controllerCaps}, nil
}

func (s *ControllerServer) ControllerExpandVolume(ctx context.Context, req *csi.ControllerExpandVolumeRequest) (*csi.ControllerExpandVolumeResponse, error) {
	klog.V(4).InfoS("handling controller rpc", "method", "ControllerExpandVolume")

	if req.GetVolumeId() == "" {
		return nil, errNoVolumeID
	}
	handle, err := parseVolumeHandle(req.GetVolumeId())
	if err != nil {
		return nil, err
	}

	capacityRange := req.GetCapacityRange()
	if capacityRange == nil {
		return nil, status.Error(codes.InvalidArgument, "capacity range is required")
	}
	requiredBytes := capacityRange.GetRequiredBytes()
	limitBytes := capacityRange.GetLimitBytes()
	if requiredBytes < 0 || limitBytes < 0 || (requiredBytes > 0 && limitBytes > 0 && requiredBytes > limitBytes) {
		return nil, status.Error(codes.InvalidArgument, "capacity range is invalid")
	}
	capacityBytes := requestedCapacityBytes(capacityRange)
	if capacityBytes <= 0 {
		return nil, status.Error(codes.InvalidArgument, "requested capacity must be greater than zero")
	}

	volumeID := req.GetVolumeId()
	if acquired := s.volumeLocks.TryAcquire(volumeID); !acquired {
		return nil, status.Errorf(codes.Aborted, util.VolumeOperationAlreadyExistsFmt, volumeID)
	}
	defer s.volumeLocks.Release(volumeID)

	quotas, err := s.client.ListNFSQuotas(ctx, handle.spaceID, handle.filesystemID, nil)
	if err != nil {
		return nil, linodeError(ctx, err, "list NFS filesystem quotas")
	}
	var rootQuota *linodego.NFSQuota
	for i := range quotas {
		if quotas[i].IsRoot {
			rootQuota = &quotas[i]
			break
		}
	}
	if rootQuota == nil {
		return nil, status.Errorf(codes.FailedPrecondition, "NFS filesystem %d has no root quota", handle.filesystemID)
	}
	if rootQuota.MaxCapacityBytes == nil {
		return nil, status.Errorf(codes.FailedPrecondition, "NFS filesystem %d root quota has no capacity", handle.filesystemID)
	}

	currentCapacityBytes := *rootQuota.MaxCapacityBytes
	if (currentCapacityBytes >= requiredBytes && (limitBytes == 0 || currentCapacityBytes <= limitBytes)) || capacityBytes == currentCapacityBytes {
		// required_bytes is a minimum, so existing capacity that already satisfies the range is a no-op success.
		return &csi.ControllerExpandVolumeResponse{
			CapacityBytes:         currentCapacityBytes,
			NodeExpansionRequired: false,
		}, nil
	}
	if capacityBytes < currentCapacityBytes {
		return nil, status.Errorf(codes.InvalidArgument, "requested capacity %d is smaller than the current root quota capacity %d", capacityBytes, currentCapacityBytes)
	}

	_, err = s.client.UpdateNFSFilesystem(ctx, handle.spaceID, handle.filesystemID, linodego.NFSFilesystemUpdateOptions{
		MaxCapacityBytes: new(capacityBytes),
	})
	if err != nil {
		return nil, linodeError(ctx, err, "update NFS filesystem")
	}

	return &csi.ControllerExpandVolumeResponse{
		CapacityBytes:         capacityBytes,
		NodeExpansionRequired: false,
	}, nil
}

func (s *ControllerServer) GetCapacity(ctx context.Context, req *csi.GetCapacityRequest) (*csi.GetCapacityResponse, error) {
	klog.V(4).InfoS("handling controller rpc", "method", "GetCapacity")

	// Future implementation will surface backend capacity information once the API semantics are known.
	_ = req
	return nil, errNotImplemented
}

func (s *ControllerServer) ListVolumes(ctx context.Context, req *csi.ListVolumesRequest) (*csi.ListVolumesResponse, error) {
	klog.V(4).InfoS("handling controller rpc", "method", "ListVolumes")

	// ListVolumes is intentionally left unimplemented. CSI makes this optional
	// even when CREATE_DELETE_VOLUME is supported, and it is not part of the
	// normal Kubernetes provisioning or mount lifecycle. The NFS API only lists
	// filesystems per space, with no global ownership or scope query, so a
	// correct implementation would require an expensive, ambiguous account-wide
	// scan without a user-facing benefit. CreateVolume idempotency/retry remains
	// the recovery path; LIST_VOLUMES is consequently not advertised.
	_ = req
	return nil, errNotImplemented
}

func (s *ControllerServer) ControllerGetVolume(ctx context.Context, req *csi.ControllerGetVolumeRequest) (*csi.ControllerGetVolumeResponse, error) {
	klog.V(4).InfoS("handling controller rpc", "method", "ControllerGetVolume")

	if req.GetVolumeId() == "" {
		return nil, errNoVolumeID
	}

	handle, err := parseVolumeHandle(req.GetVolumeId())
	if err != nil {
		return nil, err
	}

	filesystem, err := s.client.GetNFSFilesystemInSpace(ctx, handle.spaceID, handle.filesystemID)
	if err != nil {
		return nil, linodeError(ctx, err, "get NFS filesystem")
	}
	if err := validateFilesystemMountTarget(filesystem); err != nil {
		return nil, err
	}

	policy, err := s.client.GetNFSFilesystemAccessPolicy(ctx, handle.spaceID, handle.filesystemID)
	if err != nil {
		return nil, linodeError(ctx, err, "get NFS filesystem access policy")
	}

	return &csi.ControllerGetVolumeResponse{
		Volume: csiVolume(filesystem, ""),
		Status: csiControllerVolumeStatus(policy),
	}, nil
}

// TODO: Restore CSI snapshot RPCs when upstream linodego exposes the NFS snapshot API.
/*
func (s *ControllerServer) CreateSnapshot(ctx context.Context, req *csi.CreateSnapshotRequest) (*csi.CreateSnapshotResponse, error) {
	klog.V(4).InfoS("handling controller rpc", "method", "CreateSnapshot")

	label := truncateNFSLabelToMaxBytes(normalizeLabel(req.GetName()))
	if label == "" {
		return nil, errNoSnapshotName
	}

	volumeID := req.GetSourceVolumeId()
	if volumeID == "" {
		return nil, errNoVolumeID
	}

	if acquired := s.volumeLocks.TryAcquire(volumeID); !acquired {
		return nil, status.Errorf(codes.Aborted, util.VolumeOperationAlreadyExistsFmt, volumeID)
	}
	defer s.volumeLocks.Release(volumeID)

	handle, err := parseVolumeHandle(volumeID)
	if err != nil {
		return nil, err
	}

	existingSnapshot, err := s.findSnapshotByLabel(ctx, handle, label)
	if err != nil {
		return nil, linodeError(ctx, err, "list NFS snapshots")
	}
	if existingSnapshot != nil {
		return csiCreateSnapshotResponse(existingSnapshot, handle)
	}

	existsElsewhere, err := s.snapshotLabelExistsInOtherFilesystem(ctx, handle, label)
	if err != nil {
		return nil, linodeError(ctx, err, "check NFS snapshot name")
	}
	if existsElsewhere {
		return nil, status.Errorf(codes.AlreadyExists, "NFS snapshot %q already exists with a different source volume", label)
	}

	snapshot, err := s.client.CreateNFSSnapshot(ctx, handle.spaceID, handle.filesystemID, linodego.NFSSnapshotCreateOptions{
		Label: label,
	})
	if err != nil && linodego.ErrHasStatus(err, http.StatusConflict) {
		existingSnapshot, lookupErr := s.findSnapshotByLabel(ctx, handle, label)
		if lookupErr == nil && existingSnapshot != nil {
			return csiCreateSnapshotResponse(existingSnapshot, handle)
		}
		return nil, status.Errorf(codes.AlreadyExists, "NFS snapshot %q already exists with a different source volume", label)
	}
	if err != nil {
		return nil, linodeError(ctx, err, "create NFS snapshot")
	}
	snapshot, err = s.client.WaitForNFSSnapshotStatus(ctx, handle.spaceID, handle.filesystemID, snapshot.ID, linodego.NFSSnapshotStatusActive)
	if err != nil {
		return nil, linodeError(ctx, err, "wait for NFS snapshot active")
	}

	response, err := csiCreateSnapshotResponse(snapshot, handle)
	if err != nil {
		return nil, err
	}
	klog.V(4).Infof("CreateSnapshot succeeded for volume %v, Backup ID: %v", volumeID, snapshot.ID)

	return response, nil
}

func (s *ControllerServer) DeleteSnapshot(ctx context.Context, req *csi.DeleteSnapshotRequest) (*csi.DeleteSnapshotResponse, error) {
	klog.V(4).InfoS("handling controller rpc", "method", "DeleteSnapshot")

	snapshotID := req.GetSnapshotId()
	if snapshotID == "" {
		return nil, status.Error(codes.InvalidArgument, "snapshot id is required")
	}

	handle, err := parseSnapshotHandle(snapshotID)
	if err != nil {
		// CSI requires deletion of an unknown snapshot to succeed.
		//nolint:nilerr // A malformed non-empty handle is an unknown snapshot.
		return &csi.DeleteSnapshotResponse{}, nil
	}

	if err := s.client.DeleteNFSSnapshot(ctx, handle.spaceID, handle.filesystemID, handle.snapshotID); err != nil {
		if linodego.IsNotFound(err) {
			return &csi.DeleteSnapshotResponse{}, nil
		}
		return nil, linodeError(ctx, err, "delete NFS snapshot")
	}

	return &csi.DeleteSnapshotResponse{}, nil
}

func (s *ControllerServer) ListSnapshots(ctx context.Context, req *csi.ListSnapshotsRequest) (*csi.ListSnapshotsResponse, error) {
	klog.V(4).InfoS("handling controller rpc", "method", "ListSnapshots")

	snapshotID := req.GetSnapshotId()
	sourceVolumeID := req.GetSourceVolumeId()
	maxEntries := int(req.GetMaxEntries())
	if maxEntries < 0 {
		return nil, status.Errorf(codes.InvalidArgument, "max entries must not be negative: %d", maxEntries)
	}
	if snapshotID == "" && sourceVolumeID == "" {
		// external-snapshotter v8.2.0 only calls ListSnapshots with snapshot_id.
		// Supporting an unfiltered request would require account-wide traversal.
		return nil, status.Error(codes.InvalidArgument, "snapshot id or source volume id is required")
	}
	if snapshotID != "" {
		return s.listSnapshotByID(ctx, snapshotID, sourceVolumeID)
	}
	return s.listSnapshotsBySourceVolume(ctx, sourceVolumeID, req.GetStartingToken(), maxEntries)
}
*/
