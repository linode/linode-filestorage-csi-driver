package driver

import (
	"os"
	"strings"

	"github.com/container-storage-interface/spec/lib/go/csi"
	"k8s.io/klog/v2"

	"github.com/linode/linode-filestorage-csi-driver/pkg/filesystem"
)

const (
	rwPermission = os.FileMode(0o755)
)

// ensureMountPoint checks if the target path is a mount point or not.
// If not, it creates a directory at the target path.
func (ns *NodeServer) ensureMountPoint(path string, fs filesystem.FileSystem) (bool, error) {
	// Check if the target path is a mount point.
	notMnt, err := ns.mounter.IsLikelyNotMountPoint(path)
	if err != nil {
		// Checking IsNotExist returns true. If true, it means we need to create directory at the target path.
		if fs.IsNotExist(err) {
			if err = fs.MkdirAll(path, rwPermission); err != nil {
				return true, errInternal("Failed to create directory (%q): %v", path, err)
			}
		} else {
			// If the error is unknown, return an error.
			return true, errInternal("Unknown error when checking mount point (%q): %v", path, err)
		}
	}

	return notMnt, nil
}

func (ns *NodeServer) nodePublishVolume(req *csi.NodePublishVolumeRequest) (*csi.NodePublishVolumeResponse, error) {
	stagingTargetPath := req.GetStagingTargetPath()
	targetPath := req.GetTargetPath()
	volumeID := req.GetVolumeId()

	// Set mount options
	options := []string{bindMountOption}
	if capMount := req.GetVolumeCapability().GetMount(); capMount != nil {
		options = append(options, capMount.GetMountFlags()...)
	}
	accessMode := req.GetVolumeCapability().GetAccessMode().GetMode()
	if req.GetReadonly() ||
		accessMode == csi.VolumeCapability_AccessMode_SINGLE_NODE_READER_ONLY ||
		accessMode == csi.VolumeCapability_AccessMode_MULTI_NODE_READER_ONLY {
		options = append(options, "ro")
		klog.V(4).InfoS("Volume will be mounted as read-only", "volumeID", volumeID)
	}

	// Mount stagingTargetPath to targetPath
	klog.V(4).InfoS("Mounting volume", "volumeID", volumeID, "stagingTargetPath", stagingTargetPath, "targetPath", targetPath, "options", options)
	// Do we need to consider any sensitive mount options?
	if err := ns.mounter.Mount(stagingTargetPath, targetPath, nfsFilesystemType, options); err != nil {
		return nil, errInternal("NodePublishVolume could not mount %s at %s: %v", stagingTargetPath, targetPath, err)
	}

	return &csi.NodePublishVolumeResponse{}, nil
}

func (s *NodeServer) nodeStageVolume(req *csi.NodeStageVolumeRequest, source string, ips []string) (*csi.NodeStageVolumeResponse, error) {
	stagingTargetPath := req.GetStagingTargetPath()
	volumeID := req.GetVolumeId()

	klog.V(4).InfoS("Staging volume", "volumeID", volumeID, "stagingTargetPath", stagingTargetPath)

	mtlsMode := req.GetVolumeContext()[volumeContextSpaceMTLSMode]
	options := append([]string{}, req.GetVolumeCapability().GetMount().GetMountFlags()...)
	if len(options) == 0 {
		options = append(options, "vers=4.1", "proto=tcp6")
	}
	if len(ips) != 0 {
		for optionIndex, option := range options {
			if !strings.Contains(option, "remoteports=dns") {
				continue
			}
			parts := strings.Split(option, ",")
			changed := false
			for j, part := range parts {
				if part == "remoteports=dns" {
					parts[j] = "remoteports=" + strings.Join(ips, "~")
					changed = true
				}
			}
			if changed {
				options[optionIndex] = strings.Join(parts, ",")
			}
		}
	}
	options = withNoShareCache(options)
	switch mtlsMode {
	case mtlsModeRequired:
		options = append(options, mtlsMountOption)
	case mtlsModeOptional:
		mtlsOptions := append(append([]string{}, options...), mtlsMountOption)
		// TODO(moshevayner): Once the NFS service is ready, add a check for the error type to determine if the error is due to mTLS being required and failing, or if it's a different error. This would allow us to differentiate between a failed mTLS mount and other mount errors.
		if err := s.mounter.Mount(source, stagingTargetPath, nfsFilesystemType, mtlsOptions); err == nil {
			klog.V(4).InfoS("Successfully staged with mTLS", "volumeID", volumeID)
			return &csi.NodeStageVolumeResponse{}, nil
		}
		klog.V(2).InfoS("Optional mTLS mount failed, retrying without mTLS", "volumeID", volumeID, "stagingTargetPath", stagingTargetPath)
	}

	if err := s.mounter.Mount(source, stagingTargetPath, nfsFilesystemType, options); err != nil {
		return nil, errInternal("NodeStageVolume failed to stage volume %s at path %s: %v", volumeID, stagingTargetPath, err)
	}

	klog.V(4).InfoS("Successfully staged", "volumeID", volumeID)
	return &csi.NodeStageVolumeResponse{}, nil
}

// withNoShareCache appends the nosharecache mount option unless the caller
// already chose nosharecache or sharecache. Without it, staging mounts of the
// same Space can share one NFS superblock and device number when they use the
// same server address and fsid. Kubelet's GetDeviceMountRefs can then report
// the other volumes' staging mounts as references, and it never calls
// NodeUnstageVolume.
func withNoShareCache(options []string) []string {
	for _, option := range options {
		for part := range strings.SplitSeq(option, ",") {
			part = strings.TrimSpace(part)
			if part == noShareCacheMountOption || part == shareCacheMountOption {
				return options
			}
		}
	}
	return append(options, noShareCacheMountOption)
}

func nodeMountTargets(values map[string]string) (source string, ips []string) {
	if fqdn := values[volumeContextMountTarget]; fqdn != "" {
		return fqdn, nil
	}
	targets := strings.Split(values[volumeContextMountTargetIPs], ",")
	count := 0
	for _, target := range targets {
		if ip := mountTargetIP(target); ip != "" {
			if source == "" {
				source = target
			}
			targets[count] = ip
			count++
		}
	}
	return source, targets[:count]
}

func allowedMTLSMode(mode string) bool {
	switch mode {
	case mtlsModeRequired, mtlsModeOptional, mtlsModeDisabled:
		return true
	default:
		return false
	}
}
