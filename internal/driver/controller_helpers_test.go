package driver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/container-storage-interface/spec/lib/go/csi"
	"github.com/linode/linodego/v2"
	"go.uber.org/mock/gomock"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestParseCreateVolumeParameters(t *testing.T) {
	tests := []struct {
		name     string
		params   map[string]string
		want     createVolumeParameters
		wantCode codes.Code
	}{
		{
			name: "space id with tags",
			params: map[string]string{
				storageClassParamSpaceID:    " 123 ",
				storageClassParamTags:       "tag-a, tag-b,, ",
				storageClassParamRootSquash: string(linodego.NFSSquashPolicyRootSquash),
			},
			want: createVolumeParameters{
				spaceID:         123,
				tags:            []string{"tag-a", "tag-b"},
				squashPolicy:    linodego.NFSSquashPolicyRootSquash,
				squashPolicySet: true,
			},
		},
		{
			name: "space label",
			params: map[string]string{
				storageClassParamSpaceLabel: "shared-space",
			},
			want: createVolumeParameters{spaceLabel: "shared-space"},
		},
		{
			name:     "missing space selector",
			params:   map[string]string{},
			wantCode: codes.InvalidArgument,
		},
		{
			name: "unqualified parameters are ignored",
			params: map[string]string{
				"space-id": "123",
			},
			wantCode: codes.InvalidArgument,
		},
		{
			name: "mutually exclusive space selectors",
			params: map[string]string{
				storageClassParamSpaceID:    "123",
				storageClassParamSpaceLabel: "shared-space",
			},
			wantCode: codes.InvalidArgument,
		},
		{
			name: "invalid root squash",
			params: map[string]string{
				storageClassParamSpaceID:    "123",
				storageClassParamRootSquash: "invalid",
			},
			wantCode: codes.InvalidArgument,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseCreateVolumeParameters(tt.params)
			if status.Code(err) != tt.wantCode {
				t.Fatalf("parseCreateVolumeParameters() code = %v, want %v", status.Code(err), tt.wantCode)
			}
			if tt.wantCode != codes.OK {
				return
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("parseCreateVolumeParameters() = %#v, want %#v", got, tt.want)
			}
		})
	}
}

func TestParseVolumeHandle(t *testing.T) {
	tests := []struct {
		name     string
		volumeID string
		want     volumeHandle
		wantCode codes.Code
	}{
		{name: "valid", volumeID: " 123/456 ", want: volumeHandle{spaceID: 123, filesystemID: 456}},
		{name: "empty", volumeID: "", wantCode: codes.InvalidArgument},
		{name: "missing filesystem", volumeID: "123/", wantCode: codes.InvalidArgument},
		{name: "missing space", volumeID: "/456", wantCode: codes.InvalidArgument},
		{name: "too many parts", volumeID: "123/456/extra", wantCode: codes.InvalidArgument},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseVolumeHandle(tt.volumeID)
			if status.Code(err) != tt.wantCode {
				t.Fatalf("parseVolumeHandle() code = %v, want %v", status.Code(err), tt.wantCode)
			}
			if tt.wantCode != codes.OK {
				return
			}
			if got != tt.want {
				t.Fatalf("parseVolumeHandle() = %#v, want %#v", got, tt.want)
			}
		})
	}
}

func TestFormatSnapshotHandle(t *testing.T) {
	if got := formatSnapshotHandle(123, 456, 789); got != "123/456/789" {
		t.Fatalf("formatSnapshotHandle() = %q, want %q", got, "123/456/789")
	}
}

func TestParseSnapshotHandle(t *testing.T) {
	tests := []struct {
		name       string
		snapshotID string
		want       snapshotHandle
		wantCode   codes.Code
	}{
		{name: "valid", snapshotID: " 123/456/789 ", want: snapshotHandle{spaceID: 123, filesystemID: 456, snapshotID: 789}},
		{name: "empty", snapshotID: "", wantCode: codes.InvalidArgument},
		{name: "missing snapshot", snapshotID: "123/456/", wantCode: codes.InvalidArgument},
		{name: "missing filesystem", snapshotID: "123//789", wantCode: codes.InvalidArgument},
		{name: "missing space", snapshotID: "/456/789", wantCode: codes.InvalidArgument},
		{name: "too few parts", snapshotID: "123/456", wantCode: codes.InvalidArgument},
		{name: "too many parts", snapshotID: "123/456/789/extra", wantCode: codes.InvalidArgument},
		{name: "invalid space", snapshotID: "space/456/789", wantCode: codes.InvalidArgument},
		{name: "invalid filesystem", snapshotID: "123/fs/789", wantCode: codes.InvalidArgument},
		{name: "invalid snapshot", snapshotID: "123/456/snap", wantCode: codes.InvalidArgument},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseSnapshotHandle(tt.snapshotID)
			if status.Code(err) != tt.wantCode {
				t.Fatalf("parseSnapshotHandle() code = %v, want %v", status.Code(err), tt.wantCode)
			}
			if tt.wantCode != codes.OK {
				return
			}
			if got != tt.want {
				t.Fatalf("parseSnapshotHandle() = %#v, want %#v", got, tt.want)
			}
		})
	}
}

func TestParseVolumeHandleAndNodeID(t *testing.T) {
	tests := []struct {
		name     string
		volumeID string
		nodeID   string
		want     volumeHandle
		wantID   int
		wantCode codes.Code
	}{
		{name: "valid", volumeID: "123/456", nodeID: "202", want: volumeHandle{spaceID: 123, filesystemID: 456}, wantID: 202},
		{name: "invalid volume id", volumeID: "123", nodeID: "202", wantCode: codes.InvalidArgument},
		{name: "invalid node id", volumeID: "123/456", nodeID: "worker-a", wantCode: codes.InvalidArgument},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			handle, linodeID, err := parseVolumeHandleAndNodeID(tt.volumeID, tt.nodeID)
			if status.Code(err) != tt.wantCode {
				t.Fatalf("parseVolumeHandleAndNodeID() code = %v, want %v", status.Code(err), tt.wantCode)
			}
			if tt.wantCode != codes.OK {
				return
			}
			if handle != tt.want {
				t.Fatalf("parseVolumeHandleAndNodeID() handle = %#v, want %#v", handle, tt.want)
			}
			if linodeID != tt.wantID {
				t.Fatalf("parseVolumeHandleAndNodeID() linodeID = %d, want %d", linodeID, tt.wantID)
			}
		})
	}
}

func TestGetFilesystemPolicyForVolumeAndNode(t *testing.T) {
	tests := []struct {
		name           string
		volumeID       string
		nodeID         string
		setup          func(controllerTestEnv) *linodego.NFSFilesystemAccessPolicy
		wantHandle     volumeHandle
		wantID         int
		wantCode       codes.Code
		wantNotFound   bool
		wantSamePolicy bool
	}{
		{
			name:       "success",
			volumeID:   testVolumeID,
			nodeID:     "202",
			wantHandle: volumeHandle{spaceID: 123, filesystemID: 456},
			wantID:     202,
			setup: func(env controllerTestEnv) *linodego.NFSFilesystemAccessPolicy {
				policy := &linodego.NFSFilesystemAccessPolicy{FilesystemID: 456, Enabled: true, LinodeACL: []linodego.NFSFilesystemAccessPolicyLinode{{ID: 202}}}
				env.client.EXPECT().GetNFSFilesystemAccessPolicy(gomock.Any(), 123, 456).Return(policy, nil)
				return policy
			},
			wantSamePolicy: true,
		},
		{
			name:         "not found is preserved",
			volumeID:     testVolumeID,
			nodeID:       "202",
			wantNotFound: true,
			setup: func(env controllerTestEnv) *linodego.NFSFilesystemAccessPolicy {
				env.client.EXPECT().GetNFSFilesystemAccessPolicy(gomock.Any(), 123, 456).Return(nil, linodeAPIError(http.StatusNotFound))
				return nil
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			env := newControllerTestEnv(t)
			wantPolicy := tt.setup(env)

			handle, linodeID, gotPolicy, err := env.server.getFilesystemPolicyForVolumeAndNode(t.Context(), tt.volumeID, tt.nodeID)
			if tt.wantNotFound {
				if !linodego.IsNotFound(err) {
					t.Fatalf("getFilesystemPolicyForVolumeAndNode() error = %v, want not found", err)
				}
				return
			}
			if status.Code(err) != tt.wantCode {
				t.Fatalf("getFilesystemPolicyForVolumeAndNode() code = %v, want %v", status.Code(err), tt.wantCode)
			}
			if tt.wantCode != codes.OK {
				return
			}
			if handle != tt.wantHandle {
				t.Fatalf("getFilesystemPolicyForVolumeAndNode() handle = %#v, want %#v", handle, tt.wantHandle)
			}
			if linodeID != tt.wantID {
				t.Fatalf("getFilesystemPolicyForVolumeAndNode() linodeID = %d, want %d", linodeID, tt.wantID)
			}
			if tt.wantSamePolicy && gotPolicy != wantPolicy {
				t.Fatalf("getFilesystemPolicyForVolumeAndNode() policy = %#v, want %#v", gotPolicy, wantPolicy)
			}
		})
	}
}

func TestSetInitialSquashPolicyReconcilesSpaceMode(t *testing.T) {
	for _, squash := range []linodego.NFSSquashPolicy{
		linodego.NFSSquashPolicyNone,
		linodego.NFSSquashPolicyRootSquash,
		linodego.NFSSquashPolicyAllSquash,
	} {
		t.Run(string(squash), func(t *testing.T) {
			env := newControllerTestEnv(t)
			// Everything except inheritance already matches; the update is still required.
			policy := &linodego.NFSFilesystemAccessPolicy{
				Label: "policy-a", FilesystemID: 456, Enabled: true, SquashPolicy: squash,
				Protocols: []linodego.NFSProtocolVersion{linodego.NFSProtocolVersionV4},
				Status:    linodego.NFSAccessPolicyStatusActive,
			}
			want := linodego.NFSFilesystemAccessPolicyUpdateOptions{
				Inherit: new(true), Enabled: new(true), LinodeIDs: new([]int{}),
				SquashPolicy: new(squash), Protocols: new(policy.Protocols),
			}
			active := *policy
			active.Inherit = true
			gomock.InOrder(
				env.client.EXPECT().GetNFSFilesystemAccessPolicy(gomock.Any(), 123, 456).Return(policy, nil),
				env.client.EXPECT().UpdateNFSFilesystemAccessPolicy(gomock.Any(), 123, 456, want).Return(nil, nil),
				env.client.EXPECT().WaitForNFSFilesystemAccessPolicyStatus(gomock.Any(), 123, 456, linodego.NFSAccessPolicyStatusActive).Return(&active, nil),
			)
			if err := env.server.setInitialSquashPolicy(t.Context(), 123, 456, squash); err != nil {
				t.Fatalf("setInitialSquashPolicy() error = %v", err)
			}
		})
	}
	t.Run("clears stale node ACL even when inheritance and squash match", func(t *testing.T) {
		env := newControllerTestEnv(t)
		policy := linodego.NFSFilesystemAccessPolicy{
			Enabled: true, Inherit: true, SquashPolicy: linodego.NFSSquashPolicyRootSquash, LinodeACL: testLinodeACL(101),
			Protocols: []linodego.NFSProtocolVersion{linodego.NFSProtocolVersionV4},
			Status:    linodego.NFSAccessPolicyStatusActive,
		}
		active := policy
		active.LinodeACL = nil
		want := testFilesystemPolicyUpdate(true, new(true), []int{}, policy.SquashPolicy)
		gomock.InOrder(
			env.client.EXPECT().GetNFSFilesystemAccessPolicy(gomock.Any(), 123, 456).Return(&policy, nil),
			env.client.EXPECT().UpdateNFSFilesystemAccessPolicy(gomock.Any(), 123, 456, want).Return(nil, nil),
			env.client.EXPECT().WaitForNFSFilesystemAccessPolicyStatus(gomock.Any(), 123, 456, linodego.NFSAccessPolicyStatusActive).Return(&active, nil),
		)
		if err := env.server.setInitialSquashPolicy(t.Context(), 123, 456, policy.SquashPolicy); err != nil {
			t.Fatalf("setInitialSquashPolicy() error = %v", err)
		}
	})
}

func TestSetInitialSquashPolicyNodeACL(t *testing.T) {
	tests := []struct {
		name        string
		enabled     bool
		squash      linodego.NFSSquashPolicy
		ids         []int
		wantEnabled bool
		wantIDs     []int
	}{
		{
			name:   "node mode preserves disabled policy and node ACL",
			squash: linodego.NFSSquashPolicyNone,
			ids:    []int{101, 202}, wantIDs: []int{101, 202},
		},
		{
			name:    "node mode preserves enabled policy and node ACL",
			enabled: true, squash: linodego.NFSSquashPolicyNone,
			ids: []int{303, 404}, wantEnabled: true, wantIDs: []int{303, 404},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			env := newControllerTestEnv(t)
			env.server.driver.accessPolicyMode = AccessPolicyModeNode
			policy := &linodego.NFSFilesystemAccessPolicy{
				Label:        "policy-a",
				Enabled:      tt.enabled,
				LinodeACL:    testLinodeACL(tt.ids...),
				SquashPolicy: tt.squash,
				Protocols:    []linodego.NFSProtocolVersion{linodego.NFSProtocolVersionV4},
			}
			want := linodego.NFSFilesystemAccessPolicyUpdateOptions{
				Enabled:      new(tt.wantEnabled),
				LinodeIDs:    new(tt.wantIDs),
				SquashPolicy: new(linodego.NFSSquashPolicyRootSquash),
				Protocols:    new(policy.Protocols),
			}
			gomock.InOrder(
				env.client.EXPECT().GetNFSFilesystemAccessPolicy(gomock.Any(), 123, 456).Return(policy, nil),
				env.client.EXPECT().UpdateNFSFilesystemAccessPolicy(gomock.Any(), 123, 456, want).Return(&linodego.NFSFilesystemAccessPolicy{Status: linodego.NFSAccessPolicyStatusUpdating}, nil),
				env.client.EXPECT().WaitForNFSFilesystemAccessPolicyStatus(gomock.Any(), 123, 456, linodego.NFSAccessPolicyStatusActive).Return(&linodego.NFSFilesystemAccessPolicy{Status: linodego.NFSAccessPolicyStatusActive}, nil),
			)
			if err := env.server.setInitialSquashPolicy(t.Context(), 123, 456, linodego.NFSSquashPolicyRootSquash); err != nil {
				t.Fatalf("setInitialSquashPolicy() error = %v", err)
			}
		})
	}
}

func TestSetInitialSquashPolicyWaitsForTransientUpdatingPolicy(t *testing.T) {
	env := newControllerTestEnv(t)
	policy := &linodego.NFSFilesystemAccessPolicy{
		FilesystemID: 456,
		SquashPolicy: linodego.NFSSquashPolicyRootSquash,
		Status:       linodego.NFSAccessPolicyStatusUpdating,
	}
	active := *policy
	active.Enabled = true
	active.Inherit = true
	active.Status = linodego.NFSAccessPolicyStatusActive
	gomock.InOrder(
		env.client.EXPECT().GetNFSFilesystemAccessPolicy(gomock.Any(), 123, 456).Return(policy, nil),
		env.client.EXPECT().WaitForNFSFilesystemAccessPolicyStatus(gomock.Any(), 123, 456, linodego.NFSAccessPolicyStatusActive).Return(&active, nil),
	)

	if err := env.server.setInitialSquashPolicy(t.Context(), 123, 456, linodego.NFSSquashPolicyRootSquash); err != nil {
		t.Fatalf("setInitialSquashPolicy() error = %v", err)
	}
}

func TestFilesystemPolicyWaitUsesRPCDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		env := newControllerTestEnv(t)
		deadline := time.Now().Add(10 * time.Minute)
		ctx, cancel := context.WithDeadline(t.Context(), deadline)
		defer cancel()
		env.client.EXPECT().GetNFSFilesystemAccessPolicy(gomock.Any(), 123, 456).Return(&linodego.NFSFilesystemAccessPolicy{Status: linodego.NFSAccessPolicyStatusUpdating}, nil)
		env.client.EXPECT().WaitForNFSFilesystemAccessPolicyStatus(gomock.Any(), 123, 456, linodego.NFSAccessPolicyStatusActive).
			DoAndReturn(func(ctx context.Context, _, _ int, _ linodego.NFSAccessPolicyStatus) (*linodego.NFSFilesystemAccessPolicy, error) {
				<-ctx.Done()
				return nil, fmt.Errorf("backend poll interrupted: %w", ctx.Err())
			})

		err := env.server.setInitialSquashPolicy(ctx, 123, 456, linodego.NFSSquashPolicyRootSquash)
		if status.Code(err) != codes.DeadlineExceeded || time.Now().Before(deadline) {
			t.Fatalf("wait returned %v at %v, want DeadlineExceeded at %v", err, time.Now(), deadline)
		}
	})
}

func TestSetInitialSquashPolicySkipsMatchingActivePolicy(t *testing.T) {
	env := newControllerTestEnv(t)
	policy := &linodego.NFSFilesystemAccessPolicy{Enabled: true, Inherit: true, SquashPolicy: linodego.NFSSquashPolicyRootSquash, Status: linodego.NFSAccessPolicyStatusActive}
	env.client.EXPECT().GetNFSFilesystemAccessPolicy(gomock.Any(), 123, 456).Return(policy, nil)
	if err := env.server.setInitialSquashPolicy(t.Context(), 123, 456, policy.SquashPolicy); err != nil {
		t.Fatalf("setInitialSquashPolicy() error = %v", err)
	}
}

func TestSetInitialSquashPolicyReconcilesSettledPolicy(t *testing.T) {
	env := newControllerTestEnv(t)
	updating := &linodego.NFSFilesystemAccessPolicy{Status: linodego.NFSAccessPolicyStatusUpdating}
	settled := &linodego.NFSFilesystemAccessPolicy{
		Enabled: true, Inherit: true, SquashPolicy: linodego.NFSSquashPolicyNone,
		Status: linodego.NFSAccessPolicyStatusActive, Protocols: []linodego.NFSProtocolVersion{linodego.NFSProtocolVersionV4},
	}
	active := *settled
	active.SquashPolicy = linodego.NFSSquashPolicyAllSquash
	want := testFilesystemPolicyUpdate(true, new(true), []int{}, active.SquashPolicy)
	gomock.InOrder(
		env.client.EXPECT().GetNFSFilesystemAccessPolicy(gomock.Any(), 123, 456).Return(updating, nil),
		env.client.EXPECT().WaitForNFSFilesystemAccessPolicyStatus(gomock.Any(), 123, 456, linodego.NFSAccessPolicyStatusActive).Return(settled, nil),
		env.client.EXPECT().UpdateNFSFilesystemAccessPolicy(gomock.Any(), 123, 456, want).Return(nil, nil),
		env.client.EXPECT().WaitForNFSFilesystemAccessPolicyStatus(gomock.Any(), 123, 456, linodego.NFSAccessPolicyStatusActive).Return(&active, nil),
	)
	if err := env.server.setInitialSquashPolicy(t.Context(), 123, 456, active.SquashPolicy); err != nil {
		t.Fatalf("setInitialSquashPolicy() error = %v", err)
	}
}

func TestSetInitialSquashPolicyRejectsUninheritedActivePolicy(t *testing.T) {
	env := newControllerTestEnv(t)
	policy := &linodego.NFSFilesystemAccessPolicy{Enabled: true, SquashPolicy: linodego.NFSSquashPolicyAllSquash, Status: linodego.NFSAccessPolicyStatusActive}
	gomock.InOrder(
		env.client.EXPECT().GetNFSFilesystemAccessPolicy(gomock.Any(), 123, 456).Return(policy, nil),
		env.client.EXPECT().UpdateNFSFilesystemAccessPolicy(gomock.Any(), 123, 456, linodego.NFSFilesystemAccessPolicyUpdateOptions{
			Inherit: new(true), Enabled: new(true), LinodeIDs: new([]int{}), SquashPolicy: new(policy.SquashPolicy),
		}).Return(nil, nil),
		env.client.EXPECT().WaitForNFSFilesystemAccessPolicyStatus(gomock.Any(), 123, 456, linodego.NFSAccessPolicyStatusActive).Return(policy, nil),
	)
	if err := env.server.setInitialSquashPolicy(t.Context(), 123, 456, policy.SquashPolicy); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("setInitialSquashPolicy() error = %v, want FailedPrecondition", err)
	}
}

func TestRequestedCapacityBytes(t *testing.T) {
	tests := []struct {
		name          string
		capacityRange *csi.CapacityRange
		want          int64
	}{
		{name: "nil", want: 0},
		{name: "required", capacityRange: &csi.CapacityRange{RequiredBytes: 1024, LimitBytes: 2048}, want: 1024},
		{name: "limit fallback", capacityRange: &csi.CapacityRange{LimitBytes: 2048}, want: 2048},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := requestedCapacityBytes(tt.capacityRange); got != tt.want {
				t.Fatalf("requestedCapacityBytes() = %d, want %d", got, tt.want)
			}
		})
	}
}

func TestVolumeCapabilitySupported(t *testing.T) {
	tests := []struct {
		name          string
		capability    *csi.VolumeCapability
		wantSupported bool
		wantMessage   string
	}{
		{name: "nil", wantMessage: "no volume capability set"},
		{name: "block", capability: &csi.VolumeCapability{AccessType: &csi.VolumeCapability_Block{Block: &csi.VolumeCapability_BlockVolume{}}}, wantMessage: "only mount volume capabilities are supported"},
		{name: "unknown mode", capability: mountCapability(csi.VolumeCapability_AccessMode_UNKNOWN), wantMessage: "volume access mode is required"},
		{name: "single node writer", capability: mountCapability(csi.VolumeCapability_AccessMode_SINGLE_NODE_WRITER), wantSupported: true},
		{name: "single node reader only", capability: mountCapability(csi.VolumeCapability_AccessMode_SINGLE_NODE_READER_ONLY), wantSupported: true},
		{name: "multi node reader only", capability: mountCapability(csi.VolumeCapability_AccessMode_MULTI_NODE_READER_ONLY), wantSupported: true},
		{name: "multi node single writer", capability: mountCapability(csi.VolumeCapability_AccessMode_MULTI_NODE_SINGLE_WRITER), wantSupported: true},
		{name: "multi node multi writer", capability: mountCapability(csi.VolumeCapability_AccessMode_MULTI_NODE_MULTI_WRITER), wantSupported: true},
		{name: "single node single writer", capability: mountCapability(csi.VolumeCapability_AccessMode_SINGLE_NODE_SINGLE_WRITER), wantSupported: true},
		{name: "single node multi writer", capability: mountCapability(csi.VolumeCapability_AccessMode_SINGLE_NODE_MULTI_WRITER), wantSupported: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			supported, message := volumeCapabilitySupported(tt.capability)
			if supported != tt.wantSupported || message != tt.wantMessage {
				t.Fatalf("volumeCapabilitySupported() = (%v, %q), want (%v, %q)", supported, message, tt.wantSupported, tt.wantMessage)
			}
		})
	}
}

func TestValidateCreateVolumeCapabilities(t *testing.T) {
	tests := []struct {
		name         string
		capabilities []*csi.VolumeCapability
		wantCode     codes.Code
	}{
		{name: "empty", wantCode: codes.InvalidArgument},
		{name: "unsupported", capabilities: []*csi.VolumeCapability{{AccessType: &csi.VolumeCapability_Block{Block: &csi.VolumeCapability_BlockVolume{}}}}, wantCode: codes.InvalidArgument},
		{name: "supported", capabilities: []*csi.VolumeCapability{mountCapability(csi.VolumeCapability_AccessMode_MULTI_NODE_MULTI_WRITER)}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateCreateVolumeCapabilities(tt.capabilities)
			if status.Code(err) != tt.wantCode {
				t.Fatalf("validateCreateVolumeCapabilities() code = %v, want %v", status.Code(err), tt.wantCode)
			}
		})
	}
}

func TestVolumeContext(t *testing.T) {
	filesystem := &linodego.NFSFilesystem{
		ID:              456,
		SpaceID:         123,
		Region:          "us-east",
		MountTargetFQDN: new("prod-7b.nfs.us-east.linode.com:/pvc-abc-1c8"),
	}

	tests := []struct {
		name     string
		mtlsMode linodego.NFSMTLSMode
		want     map[string]string
	}{
		{
			name: "owned",
			want: map[string]string{
				volumeContextSpaceID:        "123",
				volumeContextFilesystemID:   "456",
				volumeContextMountTarget:    "prod-7b.nfs.us-east.linode.com:/pvc-abc-1c8",
				volumeContextMountTargetIPs: "",
				volumeContextRegion:         "us-east",
			},
		},
		{
			name:     "with mtls mode",
			mtlsMode: linodego.NFSMTLSModeRequired,
			want: map[string]string{
				volumeContextSpaceID:        "123",
				volumeContextFilesystemID:   "456",
				volumeContextMountTarget:    "prod-7b.nfs.us-east.linode.com:/pvc-abc-1c8",
				volumeContextMountTargetIPs: "",
				volumeContextRegion:         "us-east",
				volumeContextSpaceMTLSMode:  string(linodego.NFSMTLSModeRequired),
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := volumeContext(filesystem, tt.mtlsMode); !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("volumeContext() = %#v, want %#v", got, tt.want)
			}
		})
	}
}

func TestCSIVolume(t *testing.T) {
	filesystem := &linodego.NFSFilesystem{
		ID:               456,
		SpaceID:          123,
		Region:           "us-east",
		MaxCapacityBytes: 2048,
		MountTargetFQDN:  new("prod-7b.nfs.us-east.linode.com:/pvc-abc-1c8"),
	}

	volume := csiVolume(filesystem, "")
	if volume.GetVolumeId() != "123/456" {
		t.Fatalf("csiVolume() volume id = %q", volume.GetVolumeId())
	}
	if volume.GetCapacityBytes() != filesystem.MaxCapacityBytes {
		t.Fatalf("csiVolume() capacity = %d, want filesystem capacity %d", volume.GetCapacityBytes(), filesystem.MaxCapacityBytes)
	}

	volumeWithMTLS := csiVolume(filesystem, linodego.NFSMTLSModeOptional)
	if got := volumeWithMTLS.GetVolumeContext()[volumeContextSpaceMTLSMode]; got != string(linodego.NFSMTLSModeOptional) {
		t.Fatalf("csiVolume() mtls mode = %q", got)
	}
}

func TestLinodeError(t *testing.T) {
	tests := []struct {
		name     string
		err      error
		wantCode codes.Code
	}{
		{name: "nil"},
		{name: "not found", err: linodeAPIError(http.StatusNotFound), wantCode: codes.NotFound},
		{name: "bad request", err: linodeAPIError(http.StatusBadRequest), wantCode: codes.InvalidArgument},
		{name: "unprocessable entity", err: linodeAPIError(http.StatusUnprocessableEntity), wantCode: codes.InvalidArgument},
		{name: "unauthorized", err: linodeAPIError(http.StatusUnauthorized), wantCode: codes.PermissionDenied},
		{name: "forbidden", err: linodeAPIError(http.StatusForbidden), wantCode: codes.PermissionDenied},
		{name: "conflict", err: linodeAPIError(http.StatusConflict), wantCode: codes.FailedPrecondition},
		{name: "too many requests", err: linodeAPIError(http.StatusTooManyRequests), wantCode: codes.Unavailable},
		{name: "bad gateway", err: linodeAPIError(http.StatusBadGateway), wantCode: codes.Unavailable},
		{name: "service unavailable", err: linodeAPIError(http.StatusServiceUnavailable), wantCode: codes.Unavailable},
		{name: "gateway timeout", err: linodeAPIError(http.StatusGatewayTimeout), wantCode: codes.Unavailable},
		{name: "fallback", err: errors.New("boom"), wantCode: codes.Internal},
		{name: "HTTP client timeout while RPC is active", err: fmt.Errorf("HTTP client timeout: %w", context.DeadlineExceeded), wantCode: codes.Internal},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := linodeError(t.Context(), tt.err, "test")
			if status.Code(err) != tt.wantCode {
				t.Fatalf("linodeError() code = %v, want %v", status.Code(err), tt.wantCode)
			}
		})
	}
}

func TestLinodeErrorPreservesBackendFailureAfterRPCDeadline(t *testing.T) {
	ctx, cancel := context.WithDeadline(t.Context(), time.Time{})
	defer cancel()
	backendErr := &linodego.Error{Code: http.StatusForbidden, Message: "backend denied the request"}
	got := status.Convert(linodeError(ctx, backendErr, "get NFS filesystem access policy"))
	if got.Code() != codes.PermissionDenied || !strings.Contains(got.Message(), backendErr.Message) {
		t.Fatalf("linodeError() = %v, want PermissionDenied with the backend reason", got.Err())
	}
}

func TestNormalizeLabel(t *testing.T) {
	got := normalizeLabel("Sanity_TEST.42")
	if want := "sanity_test.42"; got != want {
		t.Fatalf("normalizeLabel() = %q, want %q", got, want)
	}
}

func TestTruncateNFSLabelToMaxBytes(t *testing.T) {
	tests := []struct {
		name  string
		label string
		want  string
	}{
		{name: "preserves label at the limit", label: strings.Repeat("a", 63), want: strings.Repeat("a", 63)},
		{name: "truncates a label over the limit", label: strings.Repeat("a", 70), want: strings.Repeat("a", 63)},
		{name: "trims a single trailing hyphen left by truncation", label: strings.Repeat("a", 62) + "-x", want: strings.Repeat("a", 62)},
		{name: "trims a run of trailing hyphens left by truncation", label: strings.Repeat("a", 61) + "--x", want: strings.Repeat("a", 61)},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := truncateNFSLabelToMaxBytes(tt.label); got != tt.want {
				t.Fatalf("truncateNFSLabelToMaxBytes(%q) = %q, want %q", tt.label, got, tt.want)
			}
		})
	}
}

func TestListOptionsForExactFields(t *testing.T) {
	options, err := listOptionsForExactFields(map[string]string{"label": "pvc-abc", "region": "us-east"})
	if err != nil {
		t.Fatalf("listOptionsForExactFields() error = %v", err)
	}

	var filter map[string]string
	if err := json.Unmarshal([]byte(options.Filter), &filter); err != nil {
		t.Fatalf("unmarshal filter: %v", err)
	}
	want := map[string]string{"label": "pvc-abc", "region": "us-east"}
	if !reflect.DeepEqual(filter, want) {
		t.Fatalf("listOptionsForExactFields() filter = %#v, want %#v", filter, want)
	}
}
