package driver

import (
	"context"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/container-storage-interface/spec/lib/go/csi"
	"github.com/linode/linodego/v2"
	"go.uber.org/mock/gomock"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	corev1 "k8s.io/api/core/v1"

	"github.com/linode/linode-filestorage-csi-driver/mocks"
	"github.com/linode/linode-filestorage-csi-driver/pkg/util"
)

const testVolumeID = "123/456"

// TODO: Restore the snapshot timestamp and its time/timestamppb imports when snapshot tests are re-enabled.
// var timestamp = new(time.Now())

type controllerTestEnv struct {
	client *mocks.MockLinodeClient
	kube   *mocks.MockKubeNodeClient
	server *ControllerServer
}

func newControllerTestEnv(t *testing.T) controllerTestEnv {
	t.Helper()

	ctrl := gomock.NewController(t)
	client := mocks.NewMockLinodeClient(ctrl)
	kubeClient := mocks.NewMockKubeNodeClient(ctrl)
	metadataSvc := &metadataService{kubeClient: kubeClient}
	return controllerTestEnv{
		client: client,
		kube:   kubeClient,
		server: &ControllerServer{
			driver:      &LinodeDriver{metadata: metadataSvc, accessPolicyMode: AccessPolicyModeSpace},
			client:      client,
			volumeLocks: util.NewVolumeLocks(),
		},
	}
}

func TestCreateVolumeSuccessCases(t *testing.T) {
	tests := []struct {
		name    string
		request *csi.CreateVolumeRequest
		setup   func(*testing.T, controllerTestEnv)
		assert  func(*testing.T, *csi.CreateVolumeResponse)
	}{
		{
			name: "creates filesystem",
			request: &csi.CreateVolumeRequest{
				Name:          "pvc-abc",
				CapacityRange: &csi.CapacityRange{RequiredBytes: 1024},
				Parameters: map[string]string{
					storageClassParamSpaceID:    "123",
					storageClassParamTags:       "tag-a, tag-b",
					storageClassParamRootSquash: string(linodego.NFSSquashPolicyRootSquash),
				},
				VolumeCapabilities: []*csi.VolumeCapability{mountCapability(csi.VolumeCapability_AccessMode_MULTI_NODE_MULTI_WRITER)},
			},
			setup: func(t *testing.T, env controllerTestEnv) {
				t.Helper()
				filesystemOptions := mustListOptionsForExactFields(t, map[string]string{"label": "pvc-abc", "region": "us-east"})
				expectRegion(env)
				env.client.EXPECT().GetNFSSpace(gomock.Any(), 123).Return(&linodego.NFSSpace{ID: 123, Label: "prod-space"}, nil)
				env.client.EXPECT().ListNFSFilesystems(gomock.Any(), 123, gomock.Eq(filesystemOptions)).Return(nil, nil)
				createFilesystem := env.client.EXPECT().
					CreateNFSFilesystem(gomock.Any(), 123, gomock.Eq(linodego.NFSFilesystemCreateOptions{
						Label:            "pvc-abc",
						Region:           "us-east",
						MaxCapacityBytes: new(int64(1024)),
						ProtocolVersions: new([]linodego.NFSProtocolVersion{linodego.NFSProtocolVersionV4}),
						Tags:             new([]string{"tag-a", "tag-b"}),
					})).
					Return(&linodego.NFSFilesystem{
						ID:               456,
						SpaceID:          123,
						Label:            "pvc-abc",
						Region:           "us-east",
						MaxCapacityBytes: 2048,
					}, nil)
				waitForFilesystem := env.client.EXPECT().WaitForNFSFilesystemStatus(gomock.Any(), 123, 456, linodego.NFSFilesystemStatusActive).Return(&linodego.NFSFilesystem{ID: 456, SpaceID: 123, Label: "pvc-abc", Region: "us-east", MaxCapacityBytes: 2048, Status: linodego.NFSFilesystemStatusActive, MountTargetFQDN: new("prod-7b.nfs.us-east.linode.com:/pvc-abc-1c8")}, nil)
				spacePolicyCall := expectSpacePolicy(env, 123, "space-policy", linodego.NFSMTLSModeRequired)
				getFilesystemPolicy := env.client.EXPECT().GetNFSFilesystemAccessPolicy(gomock.Any(), 123, 456).Return(&linodego.NFSFilesystemAccessPolicy{}, nil)
				updateFilesystemPolicy := env.client.EXPECT().UpdateNFSFilesystemAccessPolicy(gomock.Any(), 123, 456, gomock.Eq(linodego.NFSFilesystemAccessPolicyUpdateOptions{
					Inherit: new(true), Enabled: new(true), LinodeIDs: new([]int{}), SquashPolicy: new(linodego.NFSSquashPolicyRootSquash),
				})).Return(nil, nil)
				waitForFilesystemPolicy := env.client.EXPECT().WaitForNFSFilesystemAccessPolicyStatus(gomock.Any(), 123, 456, linodego.NFSAccessPolicyStatusActive).Return(&linodego.NFSFilesystemAccessPolicy{Enabled: true, Inherit: true, SquashPolicy: linodego.NFSSquashPolicyRootSquash, Status: linodego.NFSAccessPolicyStatusActive}, nil)
				gomock.InOrder(
					spacePolicyCall,
					createFilesystem,
					waitForFilesystem,
					getFilesystemPolicy,
					updateFilesystemPolicy,
					waitForFilesystemPolicy,
				)
			},
			assert: func(t *testing.T, response *csi.CreateVolumeResponse) {
				t.Helper()
				assertCreateVolumeResponse(t, response, testVolumeID, 2048, map[string]string{
					volumeContextSpaceID:        "123",
					volumeContextFilesystemID:   "456",
					volumeContextMountTarget:    "prod-7b.nfs.us-east.linode.com:/pvc-abc-1c8",
					volumeContextMountTargetIPs: "",
					volumeContextRegion:         "us-east",
					volumeContextSpaceMTLSMode:  string(linodego.NFSMTLSModeRequired),
				})
			},
		},
		{
			name: "lowercases an uppercase volume name for lookup and creation",
			request: &csi.CreateVolumeRequest{
				Name:          "Sanity-TEST-Volume",
				CapacityRange: &csi.CapacityRange{RequiredBytes: 1024},
				Parameters: map[string]string{
					storageClassParamSpaceID: "123",
				},
				VolumeCapabilities: []*csi.VolumeCapability{mountCapability(csi.VolumeCapability_AccessMode_MULTI_NODE_MULTI_WRITER)},
			},
			setup: func(t *testing.T, env controllerTestEnv) {
				t.Helper()
				filesystemOptions := mustListOptionsForExactFields(t, map[string]string{"label": "sanity-test-volume", "region": "us-east"})
				expectRegion(env)
				env.client.EXPECT().GetNFSSpace(gomock.Any(), 123).Return(&linodego.NFSSpace{ID: 123, Label: "prod-space"}, nil)
				expectSpacePolicy(env, 123, "space-policy", linodego.NFSMTLSModeRequired)
				env.client.EXPECT().ListNFSFilesystems(gomock.Any(), 123, gomock.Eq(filesystemOptions)).Return(nil, nil)
				env.client.EXPECT().
					CreateNFSFilesystem(gomock.Any(), 123, gomock.Eq(linodego.NFSFilesystemCreateOptions{
						Label:            "sanity-test-volume",
						Region:           "us-east",
						MaxCapacityBytes: new(int64(1024)),
						ProtocolVersions: new([]linodego.NFSProtocolVersion{linodego.NFSProtocolVersionV4}),
					})).
					Return(&linodego.NFSFilesystem{
						ID:      456,
						SpaceID: 123,
						Label:   "sanity-test-volume",
						Region:  "us-east",
					}, nil)
				env.client.EXPECT().WaitForNFSFilesystemStatus(gomock.Any(), 123, 456, linodego.NFSFilesystemStatusActive).Return(&linodego.NFSFilesystem{ID: 456, SpaceID: 123, Label: "sanity-test-volume", Region: "us-east", MaxCapacityBytes: 1024, Status: linodego.NFSFilesystemStatusActive, MountTargetFQDN: new("prod-7b.nfs.us-east.linode.com:/sanity-test-volume-1c8")}, nil)
			},
			assert: func(t *testing.T, response *csi.CreateVolumeResponse) {
				t.Helper()
				assertCreateVolumeResponse(t, response, testVolumeID, 1024, map[string]string{
					volumeContextSpaceID:        "123",
					volumeContextFilesystemID:   "456",
					volumeContextMountTarget:    "prod-7b.nfs.us-east.linode.com:/sanity-test-volume-1c8",
					volumeContextMountTargetIPs: "",
					volumeContextRegion:         "us-east",
					volumeContextSpaceMTLSMode:  string(linodego.NFSMTLSModeRequired),
				})
			},
		},
		// TODO: Restore snapshot clone tests when upstream linodego exposes the NFS snapshot API.
		/*
			{
				name: "lowercases an uppercase name when cloning a snapshot",
				request: &csi.CreateVolumeRequest{
					Name:          "Sanity-TEST-Restore",
					CapacityRange: &csi.CapacityRange{RequiredBytes: 3 * 1024 * 1024 * 1024},
					Parameters: map[string]string{
						storageClassParamSpaceID: "1123",
						storageClassParamTags:    "tag-a",
					},
					VolumeCapabilities: []*csi.VolumeCapability{mountCapability(csi.VolumeCapability_AccessMode_MULTI_NODE_MULTI_WRITER)},
					VolumeContentSource: &csi.VolumeContentSource{
						Type: &csi.VolumeContentSource_Snapshot{
							Snapshot: &csi.VolumeContentSource_SnapshotSource{
								SnapshotId: "123/4567/890",
							},
						},
					},
				},
				setup: func(t *testing.T, env controllerTestEnv) {
					t.Helper()
					filesystemOptions := mustListOptionsForExactFields(t, map[string]string{"label": "sanity-test-restore", "region": "us-east"})
					expectRegion(env)
					env.client.EXPECT().GetNFSSpace(gomock.Any(), 1123).Return(&linodego.NFSSpace{ID: 1123}, nil)
					env.client.EXPECT().ListNFSFilesystems(gomock.Any(), 1123, gomock.Eq(filesystemOptions)).Return(nil, nil)
					cloneFilesystem := env.client.EXPECT().CloneNFSSnapshot(gomock.Any(), 123, 4567, 890, linodego.NFSSnapshotCloneOptions{
						Label:   "sanity-test-restore",
						Region:  "us-east",
						SpaceID: new(new(1123)),
						Tags:    new([]string{"tag-a"}),
					}).Return(&linodego.NFSFilesystem{
						ID:               890,
						SourceSnapshotID: new(890),
						SpaceID:          1123,
						Label:            "sanity-test-restore",
						Region:           "us-east",
						Status:           linodego.NFSFilesystemStatusCreating,
					}, nil)
					waitForFilesystem := env.client.EXPECT().WaitForNFSFilesystemStatus(gomock.Any(), 1123, 890, linodego.NFSFilesystemStatusActive).Return(&linodego.NFSFilesystem{
						ID:               890,
						SourceSnapshotID: new(890),
						SpaceID:          1123,
						MountTargetFQDN:  new("prod-7b.nfs.us-east.linode.com:/sanity-test-restore-315"),
						Label:            "sanity-test-restore",
						Region:           "us-east",
						Status:           linodego.NFSFilesystemStatusActive,
						Tags:             []string{"tag-a"},
					}, nil)
					spacePolicyCalls := expectSpaceVPCAssociation(env, 1123, "space-policy", 123456, linodego.NFSMTLSModeOptional)
					gomock.InOrder(
						cloneFilesystem,
						waitForFilesystem,
						spacePolicyCalls[0],
						spacePolicyCalls[1],
						spacePolicyCalls[2],
					)
				},
				assert: func(t *testing.T, response *csi.CreateVolumeResponse) {
					t.Helper()
					assertCreateVolumeResponse(t, response, "1123/890", 3*1024*1024*1024, map[string]string{
						volumeContextSpaceID:       "1123",
						volumeContextFilesystemID:  "890",
						volumeContextMountTarget:   "prod-7b.nfs.us-east.linode.com:/sanity-test-restore-315",
						volumeContextMountTargetIPs: "",
						volumeContextRegion:        "us-east",
						volumeContextSpaceMTLSMode: string(linodego.NFSMTLSModeOptional),
					})
				},
			},
		*/
		{
			name: "returns existing compatible filesystem",
			request: &csi.CreateVolumeRequest{
				Name:          "pvc-abc",
				CapacityRange: &csi.CapacityRange{RequiredBytes: 1024},
				Parameters: map[string]string{
					storageClassParamSpaceID:    "123",
					storageClassParamTags:       "tag-a",
					storageClassParamRootSquash: string(linodego.NFSSquashPolicyRootSquash),
				},
				VolumeCapabilities: []*csi.VolumeCapability{mountCapability(csi.VolumeCapability_AccessMode_MULTI_NODE_MULTI_WRITER)},
			},
			setup: func(t *testing.T, env controllerTestEnv) {
				t.Helper()
				filesystemOptions := mustListOptionsForExactFields(t, map[string]string{"label": "pvc-abc", "region": "us-east"})
				expectRegion(env)
				spacePolicyCall := expectSpacePolicy(env, 123, "space-policy", linodego.NFSMTLSModeOptional)
				gomock.InOrder(
					env.client.EXPECT().GetNFSSpace(gomock.Any(), 123).Return(&linodego.NFSSpace{ID: 123}, nil),
					spacePolicyCall,
					env.client.EXPECT().ListNFSFilesystems(gomock.Any(), 123, gomock.Eq(filesystemOptions)).Return([]linodego.NFSFilesystem{{
						ID:               789,
						SpaceID:          123,
						Label:            "pvc-abc",
						Region:           "us-east",
						MaxCapacityBytes: 2048,
						Status:           linodego.NFSFilesystemStatusActive,
						MountTargetFQDN:  new("prod-7b.nfs.us-east.linode.com:/pvc-abc-315"),
						Tags:             []string{"tag-a"},
					}}, nil),
					env.client.EXPECT().WaitForNFSFilesystemStatus(gomock.Any(), 123, 789, linodego.NFSFilesystemStatusActive).Return(&linodego.NFSFilesystem{
						ID:               789,
						SpaceID:          123,
						Label:            "pvc-abc",
						Region:           "us-east",
						MaxCapacityBytes: 2048,
						Status:           linodego.NFSFilesystemStatusActive,
						MountTargetFQDN:  new("prod-7b.nfs.us-east.linode.com:/pvc-abc-315"),
						Tags:             []string{"tag-a"},
					}, nil),
					env.client.EXPECT().GetNFSFilesystemAccessPolicy(gomock.Any(), 123, 789).Return(&linodego.NFSFilesystemAccessPolicy{SquashPolicy: linodego.NFSSquashPolicyNone}, nil),
					env.client.EXPECT().UpdateNFSFilesystemAccessPolicy(gomock.Any(), 123, 789, gomock.Eq(linodego.NFSFilesystemAccessPolicyUpdateOptions{
						Inherit: new(true), Enabled: new(true), LinodeIDs: new([]int{}), SquashPolicy: new(linodego.NFSSquashPolicyRootSquash),
					})).Return(nil, nil),
					env.client.EXPECT().WaitForNFSFilesystemAccessPolicyStatus(gomock.Any(), 123, 789, linodego.NFSAccessPolicyStatusActive).Return(&linodego.NFSFilesystemAccessPolicy{Enabled: true, Inherit: true, SquashPolicy: linodego.NFSSquashPolicyRootSquash, Status: linodego.NFSAccessPolicyStatusActive}, nil),
				)
			},
			assert: func(t *testing.T, response *csi.CreateVolumeResponse) {
				t.Helper()
				assertCreateVolumeResponse(t, response, "123/789", 2048, map[string]string{
					volumeContextSpaceID:        "123",
					volumeContextFilesystemID:   "789",
					volumeContextMountTarget:    "prod-7b.nfs.us-east.linode.com:/pvc-abc-315",
					volumeContextMountTargetIPs: "",
					volumeContextRegion:         "us-east",
					volumeContextSpaceMTLSMode:  string(linodego.NFSMTLSModeOptional),
				})
			},
		},
		{
			name: "resolves space by label",
			request: &csi.CreateVolumeRequest{
				Name: "pvc-abc",
				Parameters: map[string]string{
					storageClassParamSpaceLabel: "prod-space",
					storageClassParamTags:       "tag-a",
				},
				VolumeCapabilities: []*csi.VolumeCapability{mountCapability(csi.VolumeCapability_AccessMode_MULTI_NODE_MULTI_WRITER)},
			},
			setup: func(t *testing.T, env controllerTestEnv) {
				t.Helper()
				spaceOptions := mustListOptionsForExactFields(t, map[string]string{"label": "prod-space"})
				filesystemOptions := mustListOptionsForExactFields(t, map[string]string{"label": "pvc-abc", "region": "us-east"})
				expectRegion(env)
				expectSpacePolicy(env, 123, "space-policy", linodego.NFSMTLSModeDisabled)
				env.client.EXPECT().ListNFSSpaces(gomock.Any(), gomock.Eq(spaceOptions)).Return([]linodego.NFSSpace{{ID: 123, Label: "prod-space"}}, nil)
				env.client.EXPECT().ListNFSFilesystems(gomock.Any(), 123, gomock.Eq(filesystemOptions)).Return(nil, nil)
				env.client.EXPECT().CreateNFSFilesystem(gomock.Any(), 123, gomock.Eq(linodego.NFSFilesystemCreateOptions{Label: "pvc-abc", Region: "us-east", MaxCapacityBytes: new(int64(0)), ProtocolVersions: new([]linodego.NFSProtocolVersion{linodego.NFSProtocolVersionV4}), Tags: new([]string{"tag-a"})})).Return(&linodego.NFSFilesystem{ID: 456, SpaceID: 123, Label: "pvc-abc", Region: "us-east"}, nil)
				env.client.EXPECT().WaitForNFSFilesystemStatus(gomock.Any(), 123, 456, linodego.NFSFilesystemStatusActive).Return(&linodego.NFSFilesystem{ID: 456, SpaceID: 123, Label: "pvc-abc", Region: "us-east", Status: linodego.NFSFilesystemStatusActive, MountTargetFQDN: new("prod-7b.nfs.us-east.linode.com:/pvc-abc-1c8")}, nil)
			},
			assert: func(t *testing.T, response *csi.CreateVolumeResponse) {
				t.Helper()
				assertCreateVolumeResponse(t, response, testVolumeID, 0, map[string]string{
					volumeContextSpaceID:        "123",
					volumeContextFilesystemID:   "456",
					volumeContextMountTarget:    "prod-7b.nfs.us-east.linode.com:/pvc-abc-1c8",
					volumeContextMountTargetIPs: "",
					volumeContextRegion:         "us-east",
					volumeContextSpaceMTLSMode:  string(linodego.NFSMTLSModeDisabled),
				})
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			runCreateVolumeTest(t, tt.request, tt.setup, codes.OK, tt.assert, "")
		})
	}
}

func TestCreateVolumeMountTargets(t *testing.T) {
	const fqdn = "nfs.example.com:/export"
	const ipTargets = "[2001:db8::1]:/export,[2001:db8::2]:/export"
	for _, tt := range []struct {
		name     string
		fqdn     *string
		ips      []string
		wantCode codes.Code
	}{
		{name: "both target forms", fqdn: new(fqdn), ips: strings.Split(ipTargets, ","), wantCode: codes.OK},
		{name: "FQDN only", fqdn: new(fqdn), wantCode: codes.OK},
		{name: "IP targets only", ips: strings.Split(ipTargets, ","), wantCode: codes.OK},
		{name: "empty FQDN", fqdn: new(""), ips: strings.Split(ipTargets, ","), wantCode: codes.OK},
		{name: "mixed address families", ips: []string{"192.0.2.1:/export", "[2001:db8::1]:/export"}, wantCode: codes.OK},
		{name: "IPv4 targets only", ips: []string{"192.0.2.1:/export"}, wantCode: codes.FailedPrecondition},
		{name: "IPv4-mapped targets only", ips: []string{"[::ffff:192.0.2.1]:/export"}, wantCode: codes.FailedPrecondition},
		{name: "no targets", wantCode: codes.FailedPrecondition},
		{name: "unusable IP targets", ips: []string{"", "not-an-ip:/export"}, wantCode: codes.FailedPrecondition},
	} {
		for _, path := range []struct {
			name     string
			existing bool
		}{{name: "create"}, {name: "retry", existing: true}} {
			t.Run(path.name+"/"+tt.name, func(t *testing.T) {
				env := newControllerTestEnv(t)
				expectRegion(env)
				env.client.EXPECT().GetNFSSpace(gomock.Any(), 123).Return(&linodego.NFSSpace{ID: 123}, nil)
				expectSpacePolicy(env, 123, "space-policy", linodego.NFSMTLSModeDisabled)
				filesystem := &linodego.NFSFilesystem{
					ID: 456, SpaceID: 123, Label: "pvc-abc", Region: "us-east",
					Status: linodego.NFSFilesystemStatusCreating,
				}
				options := mustListOptionsForExactFields(t, map[string]string{"label": "pvc-abc", "region": "us-east"})
				if path.existing {
					env.client.EXPECT().ListNFSFilesystems(gomock.Any(), 123, gomock.Eq(options)).Return([]linodego.NFSFilesystem{*filesystem}, nil)
				} else {
					gomock.InOrder(
						env.client.EXPECT().ListNFSFilesystems(gomock.Any(), 123, gomock.Eq(options)).Return(nil, nil),
						env.client.EXPECT().CreateNFSFilesystem(gomock.Any(), 123, gomock.Any()).Return(filesystem, nil),
					)
				}
				active := *filesystem
				active.Status = linodego.NFSFilesystemStatusActive
				active.MountTargetFQDN = tt.fqdn
				active.MountTargetIPs = tt.ips
				env.client.EXPECT().WaitForNFSFilesystemStatus(gomock.Any(), 123, 456, linodego.NFSFilesystemStatusActive).Return(&active, nil)
				response, err := env.server.CreateVolume(t.Context(), &csi.CreateVolumeRequest{
					Name: "pvc-abc", Parameters: map[string]string{storageClassParamSpaceID: "123"},
					VolumeCapabilities: []*csi.VolumeCapability{mountCapability(csi.VolumeCapability_AccessMode_MULTI_NODE_MULTI_WRITER)},
				})
				if status.Code(err) != tt.wantCode {
					t.Fatalf("CreateVolume() code = %v, want %v: %v", status.Code(err), tt.wantCode, err)
				}
				if err != nil {
					return
				}
				wantFQDN := ""
				if tt.fqdn != nil {
					wantFQDN = *tt.fqdn
				}
				values := response.GetVolume().GetVolumeContext()
				if got, present := values[volumeContextMountTarget]; !present || got != wantFQDN {
					t.Fatalf("FQDN target = %q (present %v), want %q", got, present, wantFQDN)
				}
				if got := values[volumeContextMountTargetIPs]; got != strings.Join(tt.ips, ",") {
					t.Fatalf("IP targets = %q, want %v", got, tt.ips)
				}
			})
		}
	}
}

func TestCreateVolumeWithNonAdmittingSpacePolicy(t *testing.T) {
	env := newControllerTestEnv(t)
	expectRegion(env)
	filesystem := &linodego.NFSFilesystem{
		ID:              456,
		SpaceID:         123,
		Label:           "pvc-abc",
		Region:          "us-east",
		Status:          linodego.NFSFilesystemStatusActive,
		MountTargetFQDN: new("prod-7b.nfs.us-east.linode.com:/pvc-abc-1c8"),
	}
	gomock.InOrder(
		env.client.EXPECT().GetNFSSpace(gomock.Any(), 123).Return(&linodego.NFSSpace{ID: 123}, nil),
		env.client.EXPECT().GetNFSSpaceAccessPolicy(gomock.Any(), 123).Return(&linodego.NFSSpaceAccessPolicy{
			Enabled:  false,
			VPCACL:   []linodego.NFSSpaceAccessPolicyVPC{{ID: 999}},
			Status:   linodego.NFSAccessPolicyStatusUpdating,
			MTLSMode: linodego.NFSMTLSModeRequired,
		}, nil),
		env.client.EXPECT().ListNFSFilesystems(gomock.Any(), 123, gomock.Eq(mustListOptionsForExactFields(t, map[string]string{"label": "pvc-abc", "region": "us-east"}))).Return(nil, nil),
		env.client.EXPECT().CreateNFSFilesystem(gomock.Any(), 123, gomock.Eq(linodego.NFSFilesystemCreateOptions{
			Label:            "pvc-abc",
			Region:           "us-east",
			MaxCapacityBytes: new(int64(0)),
			ProtocolVersions: new([]linodego.NFSProtocolVersion{linodego.NFSProtocolVersionV4}),
		})).Return(filesystem, nil),
		env.client.EXPECT().WaitForNFSFilesystemStatus(gomock.Any(), 123, 456, linodego.NFSFilesystemStatusActive).Return(filesystem, nil),
	)

	response, err := env.server.CreateVolume(t.Context(), &csi.CreateVolumeRequest{
		Name:               "pvc-abc",
		Parameters:         map[string]string{storageClassParamSpaceID: "123"},
		VolumeCapabilities: []*csi.VolumeCapability{mountCapability(csi.VolumeCapability_AccessMode_MULTI_NODE_MULTI_WRITER)},
	})
	if err != nil {
		t.Fatalf("CreateVolume() error = %v", err)
	}
	assertCreateVolumeResponse(t, response, testVolumeID, 0, map[string]string{
		volumeContextSpaceID:        "123",
		volumeContextFilesystemID:   "456",
		volumeContextMountTarget:    *filesystem.MountTargetFQDN,
		volumeContextMountTargetIPs: "",
		volumeContextRegion:         "us-east",
		volumeContextSpaceMTLSMode:  string(linodego.NFSMTLSModeRequired),
	})
}

func TestCreateVolumeFailureCases(t *testing.T) {
	newRequest := func(params map[string]string) *csi.CreateVolumeRequest {
		return &csi.CreateVolumeRequest{
			Name:               "pvc-abc",
			CapacityRange:      &csi.CapacityRange{RequiredBytes: 1024},
			Parameters:         params,
			VolumeCapabilities: []*csi.VolumeCapability{mountCapability(csi.VolumeCapability_AccessMode_MULTI_NODE_MULTI_WRITER)},
		}
	}
	canceledRequest := newRequest(map[string]string{storageClassParamSpaceID: "123"})
	canceledSquashRequest := newRequest(map[string]string{storageClassParamSpaceID: "123", storageClassParamRootSquash: string(linodego.NFSSquashPolicyRootSquash)})
	expectCreatePrelude := func(env controllerTestEnv) {
		expectRegion(env)
		env.client.EXPECT().GetNFSSpace(gomock.Any(), 123).Return(&linodego.NFSSpace{ID: 123}, nil)
		expectSpacePolicy(env, 123, "space-policy", linodego.NFSMTLSModeRequired)
	}
	expectCreatedFilesystem := func(env controllerTestEnv) {
		expectCreatePrelude(env)
		env.client.EXPECT().ListNFSFilesystems(gomock.Any(), 123, gomock.Any()).Return(nil, nil)
		env.client.EXPECT().CreateNFSFilesystem(gomock.Any(), 123, gomock.Any()).Return(&linodego.NFSFilesystem{ID: 456, SpaceID: 123}, nil)
		env.client.EXPECT().WaitForNFSFilesystemStatus(gomock.Any(), 123, 456, linodego.NFSFilesystemStatusActive).
			Return(&linodego.NFSFilesystem{ID: 456, SpaceID: 123, MountTargetFQDN: new("prod-7b.nfs.us-east.linode.com:/pvc-abc-1c8")}, nil)
	}
	tests := []struct {
		name        string
		request     *csi.CreateVolumeRequest
		setup       func(*testing.T, controllerTestEnv)
		wantCode    codes.Code
		wantMessage string
	}{
		{
			name: "returns Space access policy read errors before filesystem lookup",
			request: &csi.CreateVolumeRequest{
				Name:               "pvc-abc",
				Parameters:         map[string]string{storageClassParamSpaceID: "123"},
				VolumeCapabilities: []*csi.VolumeCapability{mountCapability(csi.VolumeCapability_AccessMode_MULTI_NODE_MULTI_WRITER)},
			},
			setup: func(t *testing.T, env controllerTestEnv) {
				t.Helper()
				expectRegion(env)
				env.client.EXPECT().GetNFSSpace(gomock.Any(), 123).Return(&linodego.NFSSpace{ID: 123}, nil)
				env.client.EXPECT().GetNFSSpaceAccessPolicy(gomock.Any(), 123).Return(nil, linodeAPIError(http.StatusForbidden))
			},
			wantCode:    codes.PermissionDenied,
			wantMessage: status.Convert(linodeError(context.Background(), linodeAPIError(http.StatusForbidden), "get NFS space access policy")).Message(),
		},
		{
			name: "returns create filesystem API errors",
			request: &csi.CreateVolumeRequest{
				Name:          "pvc-abc",
				CapacityRange: &csi.CapacityRange{RequiredBytes: 1024},
				Parameters:    map[string]string{storageClassParamSpaceID: "123"},
				VolumeCapabilities: []*csi.VolumeCapability{
					mountCapability(csi.VolumeCapability_AccessMode_MULTI_NODE_MULTI_WRITER),
				},
			},
			setup: func(t *testing.T, env controllerTestEnv) {
				t.Helper()
				filesystemOptions := mustListOptionsForExactFields(t, map[string]string{"label": "pvc-abc", "region": "us-east"})
				expectRegion(env)
				env.client.EXPECT().GetNFSSpace(gomock.Any(), 123).Return(&linodego.NFSSpace{ID: 123, Label: "prod-space"}, nil)
				expectSpacePolicy(env, 123, "space-policy", linodego.NFSMTLSModeDisabled)
				env.client.EXPECT().ListNFSFilesystems(gomock.Any(), 123, gomock.Eq(filesystemOptions)).Return(nil, nil)
				env.client.EXPECT().CreateNFSFilesystem(gomock.Any(), 123, gomock.Eq(linodego.NFSFilesystemCreateOptions{
					Label:            "pvc-abc",
					Region:           "us-east",
					MaxCapacityBytes: new(int64(1024)),
					ProtocolVersions: new([]linodego.NFSProtocolVersion{linodego.NFSProtocolVersionV4}),
				})).Return(nil, linodeAPIError(http.StatusServiceUnavailable))
			},
			wantCode: codes.Unavailable,
		},
		{
			name: "fails when created filesystem lacks mount target",
			request: &csi.CreateVolumeRequest{
				Name:               "pvc-abc",
				Parameters:         map[string]string{storageClassParamSpaceID: "123"},
				VolumeCapabilities: []*csi.VolumeCapability{mountCapability(csi.VolumeCapability_AccessMode_MULTI_NODE_MULTI_WRITER)},
			},
			setup: func(t *testing.T, env controllerTestEnv) {
				t.Helper()
				filesystemOptions := mustListOptionsForExactFields(t, map[string]string{"label": "pvc-abc", "region": "us-east"})
				expectRegion(env)
				env.client.EXPECT().GetNFSSpace(gomock.Any(), 123).Return(&linodego.NFSSpace{ID: 123, Label: "prod-space"}, nil)
				expectSpacePolicy(env, 123, "space-policy", linodego.NFSMTLSModeDisabled)
				env.client.EXPECT().ListNFSFilesystems(gomock.Any(), 123, gomock.Eq(filesystemOptions)).Return(nil, nil)
				env.client.EXPECT().CreateNFSFilesystem(gomock.Any(), 123, gomock.Any()).Return(&linodego.NFSFilesystem{ID: 456, SpaceID: 123, Label: "pvc-abc", Region: "us-east"}, nil)
				env.client.EXPECT().WaitForNFSFilesystemStatus(gomock.Any(), 123, 456, linodego.NFSFilesystemStatusActive).Return(&linodego.NFSFilesystem{ID: 456, SpaceID: 123, Label: "pvc-abc", Region: "us-east", Status: linodego.NFSFilesystemStatusActive}, nil)
			},
			wantCode:    codes.FailedPrecondition,
			wantMessage: "NFS filesystem 456 does not have a mount target",
		},
		{
			name: "fails when existing filesystem lacks mount target",
			request: &csi.CreateVolumeRequest{
				Name:               "pvc-abc",
				Parameters:         map[string]string{storageClassParamSpaceID: "123"},
				VolumeCapabilities: []*csi.VolumeCapability{mountCapability(csi.VolumeCapability_AccessMode_MULTI_NODE_MULTI_WRITER)},
			},
			setup: func(t *testing.T, env controllerTestEnv) {
				t.Helper()
				filesystemOptions := mustListOptionsForExactFields(t, map[string]string{"label": "pvc-abc", "region": "us-east"})
				expectRegion(env)
				env.client.EXPECT().GetNFSSpace(gomock.Any(), 123).Return(&linodego.NFSSpace{ID: 123, Label: "prod-space"}, nil)
				expectSpacePolicy(env, 123, "space-policy", linodego.NFSMTLSModeDisabled)
				env.client.EXPECT().ListNFSFilesystems(gomock.Any(), 123, gomock.Eq(filesystemOptions)).Return([]linodego.NFSFilesystem{{ID: 456, SpaceID: 123, Label: "pvc-abc", Region: "us-east"}}, nil)
				env.client.EXPECT().WaitForNFSFilesystemStatus(gomock.Any(), 123, 456, linodego.NFSFilesystemStatusActive).Return(&linodego.NFSFilesystem{ID: 456, SpaceID: 123, Label: "pvc-abc", Region: "us-east", Status: linodego.NFSFilesystemStatusActive}, nil)
			},
			wantCode:    codes.FailedPrecondition,
			wantMessage: "NFS filesystem 456 does not have a mount target",
		},
		{
			name: "fails when label matches multiple spaces",
			request: &csi.CreateVolumeRequest{
				Name:               "pvc-abc",
				Parameters:         map[string]string{storageClassParamSpaceLabel: "prod-space"},
				VolumeCapabilities: []*csi.VolumeCapability{mountCapability(csi.VolumeCapability_AccessMode_MULTI_NODE_MULTI_WRITER)},
			},
			setup: func(t *testing.T, env controllerTestEnv) {
				t.Helper()
				spaceOptions := mustListOptionsForExactFields(t, map[string]string{"label": "prod-space"})
				expectRegion(env)
				env.client.EXPECT().ListNFSSpaces(gomock.Any(), gomock.Eq(spaceOptions)).Return([]linodego.NFSSpace{{ID: 123}, {ID: 456}}, nil)
			},
			wantCode: codes.FailedPrecondition,
		},
		{
			name: "rejects a missing Space policy before filesystem creation",
			request: &csi.CreateVolumeRequest{
				Name:               "pvc-abc",
				Parameters:         map[string]string{storageClassParamSpaceID: "123"},
				VolumeCapabilities: []*csi.VolumeCapability{mountCapability(csi.VolumeCapability_AccessMode_MULTI_NODE_MULTI_WRITER)},
			},
			setup: func(t *testing.T, env controllerTestEnv) {
				t.Helper()
				expectRegion(env)
				env.client.EXPECT().GetNFSSpace(gomock.Any(), 123).Return(&linodego.NFSSpace{ID: 123}, nil)
				env.client.EXPECT().GetNFSSpaceAccessPolicy(gomock.Any(), 123).Return(nil, nil)
			},
			wantCode: codes.Internal,
		},
		{
			name: "rejects an existing filesystem with incompatible capacity",
			request: &csi.CreateVolumeRequest{
				Name: "pvc-abc",
				CapacityRange: &csi.CapacityRange{
					RequiredBytes: 2 * 1024 * 1024 * 1024,
					LimitBytes:    2 * 1024 * 1024 * 1024,
				},
				Parameters:         map[string]string{storageClassParamSpaceID: "123"},
				VolumeCapabilities: []*csi.VolumeCapability{mountCapability(csi.VolumeCapability_AccessMode_MULTI_NODE_MULTI_WRITER)},
			},
			setup: func(t *testing.T, env controllerTestEnv) {
				t.Helper()
				filesystemOptions := mustListOptionsForExactFields(t, map[string]string{"label": "pvc-abc", "region": "us-east"})
				existingCapacity := int64(1024 * 1024 * 1024)
				expectRegion(env)
				env.client.EXPECT().GetNFSSpace(gomock.Any(), 123).Return(&linodego.NFSSpace{ID: 123, Label: "prod-space"}, nil)
				expectSpacePolicy(env, 123, "space-policy", linodego.NFSMTLSModeDisabled)
				env.client.EXPECT().ListNFSFilesystems(gomock.Any(), 123, gomock.Eq(filesystemOptions)).Return([]linodego.NFSFilesystem{{
					ID: 456, SpaceID: 123, Label: "pvc-abc", Region: "us-east",
					MaxCapacityBytes: existingCapacity,
				}}, nil)
				env.client.EXPECT().WaitForNFSFilesystemStatus(gomock.Any(), 123, 456, linodego.NFSFilesystemStatusActive).Return(&linodego.NFSFilesystem{
					ID: 456, SpaceID: 123, Label: "pvc-abc", Region: "us-east",
					MaxCapacityBytes: existingCapacity,
				}, nil)
			},
			wantCode: codes.AlreadyExists,
		},
		{
			name: "returns not found for an opaque snapshot handle",
			request: &csi.CreateVolumeRequest{
				Name:          "pvc-abc",
				CapacityRange: &csi.CapacityRange{RequiredBytes: 3 * 1024 * 1024 * 1024},
				Parameters: map[string]string{
					storageClassParamSpaceID: "123",
					storageClassParamTags:    "tag-a",
				},
				VolumeCapabilities: []*csi.VolumeCapability{mountCapability(csi.VolumeCapability_AccessMode_MULTI_NODE_MULTI_WRITER)},
				VolumeContentSource: &csi.VolumeContentSource{
					Type: &csi.VolumeContentSource_Snapshot{
						Snapshot: &csi.VolumeContentSource_SnapshotSource{
							SnapshotId: "non-existing-snapshot-id",
						},
					},
				},
			},
			wantCode:    codes.NotFound,
			wantMessage: `snapshot id "non-existing-snapshot-id" was not found`,
		},
		{
			name: "rejects an empty snapshot source",
			request: &csi.CreateVolumeRequest{
				Name:               "pvc-abc",
				Parameters:         map[string]string{storageClassParamSpaceID: "123"},
				VolumeCapabilities: []*csi.VolumeCapability{mountCapability(csi.VolumeCapability_AccessMode_MULTI_NODE_MULTI_WRITER)},
				VolumeContentSource: &csi.VolumeContentSource{
					Type: &csi.VolumeContentSource_Snapshot{
						Snapshot: &csi.VolumeContentSource_SnapshotSource{},
					},
				},
			},
			wantCode:    codes.InvalidArgument,
			wantMessage: "snapshot id is required",
		},
		// TODO: Restore snapshot clone tests when upstream linodego exposes the NFS snapshot API.
		{
			name:    "maps cancellation while resolving the region",
			request: canceledRequest,
			setup: func(t *testing.T, env controllerTestEnv) {
				t.Helper()
				env.kube.EXPECT().ListNodes(gomock.Any()).Return(nil, errInterrupted)
			},
			wantCode: codes.Canceled,
		},
		{
			name:    "maps cancellation while getting the Space",
			request: canceledRequest,
			setup: func(t *testing.T, env controllerTestEnv) {
				t.Helper()
				expectRegion(env)
				env.client.EXPECT().GetNFSSpace(gomock.Any(), 123).Return(nil, errInterrupted)
			},
			wantCode: codes.Canceled,
		},
		{
			name: "maps cancellation while listing Spaces by label",
			request: &csi.CreateVolumeRequest{
				Name:               "pvc-abc",
				Parameters:         map[string]string{storageClassParamSpaceLabel: "prod-space"},
				VolumeCapabilities: []*csi.VolumeCapability{mountCapability(csi.VolumeCapability_AccessMode_MULTI_NODE_MULTI_WRITER)},
			},
			setup: func(t *testing.T, env controllerTestEnv) {
				t.Helper()
				expectRegion(env)
				env.client.EXPECT().ListNFSSpaces(gomock.Any(), gomock.Any()).Return(nil, errInterrupted)
			},
			wantCode: codes.Canceled,
		},
		{
			name:    "maps cancellation while looking up the filesystem",
			request: canceledRequest,
			setup: func(t *testing.T, env controllerTestEnv) {
				t.Helper()
				expectCreatePrelude(env)
				env.client.EXPECT().ListNFSFilesystems(gomock.Any(), 123, gomock.Any()).Return(nil, errInterrupted)
			},
			wantCode: codes.Canceled,
		},
		{
			name:    "maps cancellation while waiting for an existing filesystem",
			request: canceledRequest,
			setup: func(t *testing.T, env controllerTestEnv) {
				t.Helper()
				expectCreatePrelude(env)
				env.client.EXPECT().ListNFSFilesystems(gomock.Any(), 123, gomock.Any()).Return([]linodego.NFSFilesystem{{ID: 456, SpaceID: 123, Label: "pvc-abc", Region: "us-east"}}, nil)
				env.client.EXPECT().WaitForNFSFilesystemStatus(gomock.Any(), 123, 456, linodego.NFSFilesystemStatusActive).Return(nil, errInterrupted)
			},
			wantCode: codes.Canceled,
		},
		{
			name:    "maps cancellation while waiting for a new filesystem",
			request: canceledRequest,
			setup: func(t *testing.T, env controllerTestEnv) {
				t.Helper()
				expectCreatePrelude(env)
				env.client.EXPECT().ListNFSFilesystems(gomock.Any(), 123, gomock.Any()).Return(nil, nil)
				env.client.EXPECT().CreateNFSFilesystem(gomock.Any(), 123, gomock.Any()).Return(&linodego.NFSFilesystem{ID: 456, SpaceID: 123}, nil)
				env.client.EXPECT().WaitForNFSFilesystemStatus(gomock.Any(), 123, 456, linodego.NFSFilesystemStatusActive).Return(nil, errInterrupted)
			},
			wantCode: codes.Canceled,
		},
		{
			name:    "maps cancellation while reading the squash policy",
			request: canceledSquashRequest,
			setup: func(t *testing.T, env controllerTestEnv) {
				t.Helper()
				expectCreatedFilesystem(env)
				env.client.EXPECT().GetNFSFilesystemAccessPolicy(gomock.Any(), 123, 456).Return(nil, errInterrupted)
			},
			wantCode: codes.Canceled,
		},
		{
			name:    "maps cancellation while waiting for the squash policy",
			request: canceledSquashRequest,
			setup: func(t *testing.T, env controllerTestEnv) {
				t.Helper()
				expectCreatedFilesystem(env)
				env.client.EXPECT().GetNFSFilesystemAccessPolicy(gomock.Any(), 123, 456).Return(&linodego.NFSFilesystemAccessPolicy{SquashPolicy: linodego.NFSSquashPolicyNone}, nil)
				env.client.EXPECT().UpdateNFSFilesystemAccessPolicy(gomock.Any(), 123, 456, gomock.Any()).Return(nil, nil)
				env.client.EXPECT().WaitForNFSFilesystemAccessPolicyStatus(gomock.Any(), 123, 456, linodego.NFSAccessPolicyStatusActive).Return(nil, errInterrupted)
			},
			wantCode: codes.Canceled,
		},
		{
			name:    "maps cancellation while updating the squash policy in node mode",
			request: canceledSquashRequest,
			setup: func(t *testing.T, env controllerTestEnv) {
				t.Helper()
				env.server.driver.accessPolicyMode = AccessPolicyModeNode
				expectCreatedFilesystem(env)
				env.client.EXPECT().GetNFSFilesystemAccessPolicy(gomock.Any(), 123, 456).Return(&linodego.NFSFilesystemAccessPolicy{SquashPolicy: linodego.NFSSquashPolicyNone}, nil)
				env.client.EXPECT().UpdateNFSFilesystemAccessPolicy(gomock.Any(), 123, 456, gomock.Any()).Return(nil, errInterrupted)
			},
			wantCode: codes.Canceled,
		},
		{
			name:    "maps cancellation while updating the squash policy",
			request: canceledSquashRequest,
			setup: func(t *testing.T, env controllerTestEnv) {
				t.Helper()
				expectCreatedFilesystem(env)
				env.client.EXPECT().GetNFSFilesystemAccessPolicy(gomock.Any(), 123, 456).Return(&linodego.NFSFilesystemAccessPolicy{SquashPolicy: linodego.NFSSquashPolicyNone}, nil)
				env.client.EXPECT().UpdateNFSFilesystemAccessPolicy(gomock.Any(), 123, 456, gomock.Any()).Return(nil, errInterrupted)
			},
			wantCode: codes.Canceled,
		},
		/*
			{
				name: "returns not found for an unknown structured snapshot source",
				request: &csi.CreateVolumeRequest{
					Name:          "pvc-abc",
					CapacityRange: &csi.CapacityRange{RequiredBytes: 3 * 1024 * 1024 * 1024},
					Parameters: map[string]string{
						storageClassParamSpaceID: "123",
						storageClassParamTags:    "tag-a",
					},
					VolumeCapabilities: []*csi.VolumeCapability{mountCapability(csi.VolumeCapability_AccessMode_MULTI_NODE_MULTI_WRITER)},
					VolumeContentSource: &csi.VolumeContentSource{
						Type: &csi.VolumeContentSource_Snapshot{
							Snapshot: &csi.VolumeContentSource_SnapshotSource{SnapshotId: "123/4567/890"},
						},
					},
				},
				setup: func(t *testing.T, env controllerTestEnv) {
					t.Helper()
					filesystemOptions := mustListOptionsForExactFields(t, map[string]string{"label": "pvc-abc", "region": "us-east"})
					expectRegion(env)
					env.client.EXPECT().GetNFSSpace(gomock.Any(), 123).Return(&linodego.NFSSpace{ID: 123}, nil)
					env.client.EXPECT().ListNFSFilesystems(gomock.Any(), 123, gomock.Eq(filesystemOptions)).Return(nil, nil)
					env.client.EXPECT().CloneNFSSnapshot(gomock.Any(), 123, 4567, 890, gomock.Any()).Return(nil, linodeAPIError(http.StatusNotFound))
				},
				wantCode: codes.NotFound,
			},
			{
				name: "Gateway timeout while cloning",
				request: &csi.CreateVolumeRequest{
					Name:          "pvc-abc",
					CapacityRange: &csi.CapacityRange{RequiredBytes: 3 * 1024 * 1024 * 1024},
					Parameters: map[string]string{
						storageClassParamSpaceID: "123",
						storageClassParamTags:    "tag-a",
					},
					VolumeCapabilities: []*csi.VolumeCapability{mountCapability(csi.VolumeCapability_AccessMode_MULTI_NODE_MULTI_WRITER)},
					VolumeContentSource: &csi.VolumeContentSource{
						Type: &csi.VolumeContentSource_Snapshot{
							Snapshot: &csi.VolumeContentSource_SnapshotSource{
								SnapshotId: "123/4567/890",
							},
						},
					},
				},
				setup: func(t *testing.T, env controllerTestEnv) {
					t.Helper()
					filesystemOptions := mustListOptionsForExactFields(t, map[string]string{"label": "pvc-abc", "region": "us-east"})
					expectRegion(env)
					env.client.EXPECT().GetNFSSpace(gomock.Any(), 123).Return(&linodego.NFSSpace{ID: 123}, nil)
					env.client.EXPECT().ListNFSFilesystems(gomock.Any(), 123, gomock.Eq(filesystemOptions)).Return(nil, nil)
					env.client.EXPECT().CloneNFSSnapshot(gomock.Any(), 123, 4567, 890, linodego.NFSSnapshotCloneOptions{
						Label:   "pvc-abc",
						Region:  "us-east",
						SpaceID: new(new(123)),
						Tags:    new([]string{"tag-a"}),
					}).Return(nil, &linodego.Error{Code: http.StatusGatewayTimeout, Message: "unavailable"})
				},
				wantCode: codes.Unavailable,
			},
			{
				name: "fails while waiting for cloned filesystem",
				request: &csi.CreateVolumeRequest{
					Name:          "pvc-abc",
					CapacityRange: &csi.CapacityRange{RequiredBytes: 3 * 1024 * 1024 * 1024},
					Parameters: map[string]string{
						storageClassParamSpaceID: "123",
						storageClassParamTags:    "tag-a",
					},
					VolumeCapabilities: []*csi.VolumeCapability{mountCapability(csi.VolumeCapability_AccessMode_MULTI_NODE_MULTI_WRITER)},
					VolumeContentSource: &csi.VolumeContentSource{
						Type: &csi.VolumeContentSource_Snapshot{
							Snapshot: &csi.VolumeContentSource_SnapshotSource{
								SnapshotId: "123/4567/890",
							},
						},
					},
				},
				setup: func(t *testing.T, env controllerTestEnv) {
					t.Helper()
					filesystemOptions := mustListOptionsForExactFields(t, map[string]string{"label": "pvc-abc", "region": "us-east"})
					expectRegion(env)
					env.client.EXPECT().GetNFSSpace(gomock.Any(), 123).Return(&linodego.NFSSpace{ID: 123}, nil)
					env.client.EXPECT().ListNFSFilesystems(gomock.Any(), 123, gomock.Eq(filesystemOptions)).Return(nil, nil)
					env.client.EXPECT().CloneNFSSnapshot(gomock.Any(), 123, 4567, 890, linodego.NFSSnapshotCloneOptions{
						Label:   "pvc-abc",
						Region:  "us-east",
						SpaceID: new(new(123)),
						Tags:    new([]string{"tag-a"}),
					}).Return(&linodego.NFSFilesystem{ID: 890, SpaceID: 123, Label: "pvc-abc", Region: "us-east"}, nil)
					env.client.EXPECT().WaitForNFSFilesystemStatus(gomock.Any(), 123, 890, linodego.NFSFilesystemStatusActive).Return(nil, &linodego.Error{Code: http.StatusGatewayTimeout})
				},
				wantCode: codes.Unavailable,
			},
		*/
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			runCreateVolumeTest(t, tt.request, tt.setup, tt.wantCode, nil, tt.wantMessage)
		})
	}
}

// TODO: Restore snapshot clone contract tests when upstream linodego exposes the NFS snapshot API.
/*
func TestCreateVolumeSnapshotCloneContracts(t *testing.T) {
	newRequest := func() *csi.CreateVolumeRequest {
		return &csi.CreateVolumeRequest{
			Name:          "pvc-abc",
			CapacityRange: &csi.CapacityRange{RequiredBytes: 3 * 1024 * 1024 * 1024},
			Parameters: map[string]string{
				storageClassParamSpaceID: "1123",
				storageClassParamTags:    "tag-a",
			},
			VolumeCapabilities: []*csi.VolumeCapability{mountCapability(csi.VolumeCapability_AccessMode_MULTI_NODE_MULTI_WRITER)},
			VolumeContentSource: &csi.VolumeContentSource{
				Type: &csi.VolumeContentSource_Snapshot{
					Snapshot: &csi.VolumeContentSource_SnapshotSource{SnapshotId: "123/4567/890"},
				},
			},
		}
	}

	t.Run("retries an existing compatible clone", func(t *testing.T) {
		filesystemOptions := mustListOptionsForExactFields(t, map[string]string{"label": "pvc-abc", "region": "us-east"})
		runCreateVolumeTest(t, newRequest(), func(t *testing.T, env controllerTestEnv) {
			t.Helper()
			expectRegion(env)
			env.client.EXPECT().GetNFSSpace(gomock.Any(), 1123).Return(&linodego.NFSSpace{ID: 1123}, nil)
			env.client.EXPECT().ListNFSFilesystems(gomock.Any(), 1123, gomock.Eq(filesystemOptions)).Return([]linodego.NFSFilesystem{{
				ID:               890,
				SpaceID:          1123,
				Label:            "pvc-abc",
				Region:           "us-east",
				SourceSnapshotID: new(890),
				Tags:             []string{"tag-a"},
			}}, nil)
			waitForFilesystem := env.client.EXPECT().WaitForNFSFilesystemStatus(gomock.Any(), 1123, 890, linodego.NFSFilesystemStatusActive).Return(&linodego.NFSFilesystem{
				ID:               890,
				SpaceID:          1123,
				Label:            "pvc-abc",
				Region:           "us-east",
				SourceSnapshotID: new(890),
				Tags:             []string{"tag-a"},
				MountTargetFQDN:  new("prod-7b.nfs.us-east.linode.com:/pvc-abc-315"),
			}, nil)
			getSpacePolicy := env.client.EXPECT().GetNFSSpaceAccessPolicy(gomock.Any(), 1123).Return(&linodego.NFSSpaceAccessPolicy{MTLSMode: linodego.NFSMTLSModeOptional}, nil)
			updateSpacePolicy := env.client.EXPECT().UpdateNFSSpaceAccessPolicy(gomock.Any(), 1123, gomock.Eq(linodego.NFSSpaceAccessPolicyUpdateOptions{
				Label:    new(""),
				Enabled:  new(true),
				VPCs:     new([]linodego.NFSSpaceAccessPolicyVPCOptions{{ID: 123456}}),
				MTLSMode: new(linodego.NFSMTLSModeOptional),
			})).Return(&linodego.NFSSpaceAccessPolicy{}, nil)
			waitForSpacePolicy := env.client.EXPECT().WaitForNFSSpaceAccessPolicyStatus(gomock.Any(), 1123, linodego.NFSAccessPolicyStatusActive).Return(&linodego.NFSSpaceAccessPolicy{}, nil)
			gomock.InOrder(
				waitForFilesystem,
				getSpacePolicy,
				updateSpacePolicy,
				waitForSpacePolicy,
			)
		}, codes.OK, func(t *testing.T, response *csi.CreateVolumeResponse) {
			t.Helper()
			assertCreateVolumeResponse(t, response, "1123/890", 3*1024*1024*1024, map[string]string{
				volumeContextSpaceID:       "1123",
				volumeContextFilesystemID:  "890",
				volumeContextMountTarget:   "prod-7b.nfs.us-east.linode.com:/pvc-abc-315",
				volumeContextMountTargetIPs: "",
				volumeContextRegion:        "us-east",
				volumeContextSpaceMTLSMode: string(linodego.NFSMTLSModeOptional),
			})
		}, "")
	})

	t.Run("rejects an existing filesystem from another snapshot", func(t *testing.T) {
		filesystemOptions := mustListOptionsForExactFields(t, map[string]string{"label": "pvc-abc", "region": "us-east"})
		runCreateVolumeTest(t, newRequest(), func(t *testing.T, env controllerTestEnv) {
			t.Helper()
			expectRegion(env)
			env.client.EXPECT().GetNFSSpace(gomock.Any(), 1123).Return(&linodego.NFSSpace{ID: 1123}, nil)
			env.client.EXPECT().ListNFSFilesystems(gomock.Any(), 1123, gomock.Eq(filesystemOptions)).Return([]linodego.NFSFilesystem{{
				ID:               891,
				SpaceID:          1123,
				Label:            "pvc-abc",
				Region:           "us-east",
				SourceSnapshotID: new(889),
				Tags:             []string{"tag-a"},
			}}, nil)
		}, codes.AlreadyExists, nil, "")
	})

	t.Run("rejects an existing filesystem without a source snapshot", func(t *testing.T) {
		filesystemOptions := mustListOptionsForExactFields(t, map[string]string{"label": "pvc-abc", "region": "us-east"})
		runCreateVolumeTest(t, newRequest(), func(t *testing.T, env controllerTestEnv) {
			t.Helper()
			expectRegion(env)
			env.client.EXPECT().GetNFSSpace(gomock.Any(), 1123).Return(&linodego.NFSSpace{ID: 1123}, nil)
			env.client.EXPECT().ListNFSFilesystems(gomock.Any(), 1123, gomock.Eq(filesystemOptions)).Return([]linodego.NFSFilesystem{{
				ID:      891,
				SpaceID: 1123,
				Label:   "pvc-abc",
				Region:  "us-east",
			}}, nil)
		}, codes.AlreadyExists, nil, `NFS filesystem 891 ("pvc-abc") does not identify a source snapshot; requested snapshot 890`)
	})

	t.Run("rejects an existing clone with incompatible tags", func(t *testing.T) {
		filesystemOptions := mustListOptionsForExactFields(t, map[string]string{"label": "pvc-abc", "region": "us-east"})
		runCreateVolumeTest(t, newRequest(), func(t *testing.T, env controllerTestEnv) {
			t.Helper()
			expectRegion(env)
			env.client.EXPECT().GetNFSSpace(gomock.Any(), 1123).Return(&linodego.NFSSpace{ID: 1123}, nil)
			env.client.EXPECT().ListNFSFilesystems(gomock.Any(), 1123, gomock.Eq(filesystemOptions)).Return([]linodego.NFSFilesystem{{
				ID:               890,
				SpaceID:          1123,
				Label:            "pvc-abc",
				Region:           "us-east",
				SourceSnapshotID: new(890),
				Tags:             []string{"tag-b"},
			}}, nil)
			env.client.EXPECT().WaitForNFSFilesystemStatus(gomock.Any(), 1123, 890, linodego.NFSFilesystemStatusActive).Return(&linodego.NFSFilesystem{
				ID:               890,
				SpaceID:          1123,
				Label:            "pvc-abc",
				Region:           "us-east",
				SourceSnapshotID: new(890),
				Tags:             []string{"tag-b"},
				MountTargetFQDN:  new("prod-7b.nfs.us-east.linode.com:/pvc-abc-315"),
			}, nil)
		}, codes.AlreadyExists, nil, "")
	})

	t.Run("rejects an active clone without a mount target", func(t *testing.T) {
		filesystemOptions := mustListOptionsForExactFields(t, map[string]string{"label": "pvc-abc", "region": "us-east"})
		runCreateVolumeTest(t, newRequest(), func(t *testing.T, env controllerTestEnv) {
			t.Helper()
			expectRegion(env)
			env.client.EXPECT().GetNFSSpace(gomock.Any(), 1123).Return(&linodego.NFSSpace{ID: 1123}, nil)
			env.client.EXPECT().ListNFSFilesystems(gomock.Any(), 1123, gomock.Eq(filesystemOptions)).Return(nil, nil)
			env.client.EXPECT().CloneNFSSnapshot(gomock.Any(), 123, 4567, 890, linodego.NFSSnapshotCloneOptions{
				Label:   "pvc-abc",
				Region:  "us-east",
				SpaceID: new(new(1123)),
				Tags:    new([]string{"tag-a"}),
			}).Return(&linodego.NFSFilesystem{ID: 890, SpaceID: 1123, Label: "pvc-abc", Region: "us-east"}, nil)
			env.client.EXPECT().WaitForNFSFilesystemStatus(gomock.Any(), 1123, 890, linodego.NFSFilesystemStatusActive).Return(&linodego.NFSFilesystem{
				ID: 890, SpaceID: 1123, Label: "pvc-abc", Region: "us-east", Status: linodego.NFSFilesystemStatusActive,
			}, nil)
		}, codes.FailedPrecondition, nil, "NFS filesystem 890 does not have a mount target")
	})

	t.Run("rejects unsupported volume source before provisioning", func(t *testing.T) {
		request := newRequest()
		request.VolumeContentSource = &csi.VolumeContentSource{
			Type: &csi.VolumeContentSource_Volume{
				Volume: &csi.VolumeContentSource_VolumeSource{VolumeId: "123/456"},
			},
		}
		runCreateVolumeTest(t, request, nil, codes.InvalidArgument, nil, "unsupported volume content source")
	})
}
*/

// errInterrupted is a backend failure caused by the canceled RPC context.
var errInterrupted = fmt.Errorf("backend interrupted: %w", context.Canceled)

// rpcContext returns the context for a table case. Cases that expect Canceled
// run with a canceled context so the mapping of backend context errors is exercised.
func rpcContext(t *testing.T, wantCode codes.Code) context.Context {
	t.Helper()
	if wantCode != codes.Canceled {
		return context.Background()
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	return ctx
}

func runCreateVolumeTest(t *testing.T, request *csi.CreateVolumeRequest, setup func(*testing.T, controllerTestEnv), wantCode codes.Code, assert func(*testing.T, *csi.CreateVolumeResponse), wantMessage string) {
	t.Helper()

	env := newControllerTestEnv(t)
	if setup != nil {
		setup(t, env)
	}

	response, err := env.server.CreateVolume(rpcContext(t, wantCode), request)
	if status.Code(err) != wantCode {
		t.Fatalf("CreateVolume() code = %v, want %v", status.Code(err), wantCode)
	}
	if wantCode != codes.OK {
		if wantMessage != "" {
			if got := status.Convert(err).Message(); got != wantMessage {
				t.Fatalf("CreateVolume() message = %q, want %q", got, wantMessage)
			}
		}
		return
	}
	if assert != nil {
		assert(t, response)
	}
}

func mustListOptionsForExactFields(t *testing.T, fields map[string]string) *linodego.ListOptions {
	t.Helper()

	options, err := listOptionsForExactFields(fields)
	if err != nil {
		t.Fatalf("list options: %v", err)
	}
	return options
}

func expectRegion(env controllerTestEnv) {
	env.kube.EXPECT().ListNodes(gomock.Any()).Return(&corev1.NodeList{Items: []corev1.Node{
		*newTestNode("worker-a", "us-east", "", ""),
	}}, nil)
}

func expectSpacePolicy(env controllerTestEnv, spaceID int, label string, mtlsMode linodego.NFSMTLSMode) *gomock.Call {
	return env.client.EXPECT().GetNFSSpaceAccessPolicy(gomock.Any(), spaceID).Return(&linodego.NFSSpaceAccessPolicy{
		Label:    label,
		MTLSMode: mtlsMode,
	}, nil)
}

func assertCreateVolumeResponse(t *testing.T, response *csi.CreateVolumeResponse, wantVolumeID string, wantCapacity int64, wantContext map[string]string) {
	t.Helper()

	volume := response.GetVolume()
	if volume.GetVolumeId() != wantVolumeID {
		t.Fatalf("unexpected volume id %q", volume.GetVolumeId())
	}
	if volume.GetCapacityBytes() != wantCapacity {
		t.Fatalf("unexpected capacity %d", volume.GetCapacityBytes())
	}
	if !reflect.DeepEqual(volume.GetVolumeContext(), wantContext) {
		t.Fatalf("unexpected volume context %#v", volume.GetVolumeContext())
	}
}

func testLinodeACL(ids ...int) []linodego.NFSFilesystemAccessPolicyLinode {
	acl := make([]linodego.NFSFilesystemAccessPolicyLinode, 0, len(ids))
	for _, id := range ids {
		acl = append(acl, linodego.NFSFilesystemAccessPolicyLinode{ID: id})
	}
	return acl
}

func testFilesystemPolicyUpdate(enabled bool, inherit *bool, linodeIDs []int, squashPolicy linodego.NFSSquashPolicy) linodego.NFSFilesystemAccessPolicyUpdateOptions {
	return linodego.NFSFilesystemAccessPolicyUpdateOptions{
		Enabled:      new(enabled),
		Inherit:      inherit,
		LinodeIDs:    new(linodeIDs),
		SquashPolicy: new(squashPolicy),
		Protocols:    new([]linodego.NFSProtocolVersion{linodego.NFSProtocolVersionV4}),
	}
}

func TestDeleteVolume(t *testing.T) {
	tests := []struct {
		name     string
		request  *csi.DeleteVolumeRequest
		setup    func(controllerTestEnv)
		wantCode codes.Code
	}{
		{
			name:    "malformed non-empty volume id is success",
			request: &csi.DeleteVolumeRequest{VolumeId: "not-a-volume-handle"},
		},
		{
			name:     "empty volume id",
			request:  &csi.DeleteVolumeRequest{},
			wantCode: codes.InvalidArgument,
		},
		{
			name:    "whitespace volume id is success",
			request: &csi.DeleteVolumeRequest{VolumeId: " \t "},
		},
		{
			name:    "not found is success",
			request: &csi.DeleteVolumeRequest{VolumeId: testVolumeID},
			setup: func(env controllerTestEnv) {
				env.client.EXPECT().DeleteNFSFilesystem(gomock.Any(), 123, 456).Return(linodeAPIError(http.StatusNotFound))
			},
		},
		{
			name:     "non-not-found error is preserved",
			request:  &csi.DeleteVolumeRequest{VolumeId: testVolumeID},
			wantCode: codes.FailedPrecondition,
			setup: func(env controllerTestEnv) {
				env.client.EXPECT().DeleteNFSFilesystem(gomock.Any(), 123, 456).Return(linodeAPIError(http.StatusConflict))
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			env := newControllerTestEnv(t)
			if tt.setup != nil {
				tt.setup(env)
			}

			response, err := env.server.DeleteVolume(context.Background(), tt.request)
			if status.Code(err) != tt.wantCode {
				t.Fatalf("DeleteVolume() code = %v, want %v (err = %v)", status.Code(err), tt.wantCode, err)
			}
			if tt.wantCode != codes.OK {
				return
			}
			if !reflect.DeepEqual(response, &csi.DeleteVolumeResponse{}) {
				t.Fatalf("DeleteVolume() response = %#v, want empty response", response)
			}
		})
	}
}

func TestControllerPublishVolume(t *testing.T) {
	tests := []struct {
		name     string
		request  *csi.ControllerPublishVolumeRequest
		setup    func(controllerTestEnv)
		wantCode codes.Code
	}{
		{
			name: "adds node and enables policy",
			request: &csi.ControllerPublishVolumeRequest{
				VolumeId:         testVolumeID,
				NodeId:           "202",
				VolumeCapability: mountCapability(csi.VolumeCapability_AccessMode_MULTI_NODE_MULTI_WRITER),
			},
			setup: func(env controllerTestEnv) {
				policy := &linodego.NFSFilesystemAccessPolicy{
					FilesystemID: 456,
					Label:        "policy-a",
					Enabled:      false,
					LinodeACL:    testLinodeACL(101),
					SquashPolicy: linodego.NFSSquashPolicyNone,
					Protocols:    []linodego.NFSProtocolVersion{linodego.NFSProtocolVersionV4},
				}
				env.client.EXPECT().GetNFSFilesystemAccessPolicy(gomock.Any(), 123, 456).Return(policy, nil)
				env.client.EXPECT().UpdateNFSFilesystemAccessPolicy(gomock.Any(), 123, 456, gomock.Eq(testFilesystemPolicyUpdate(true, new(false), []int{101, 202}, linodego.NFSSquashPolicyNone))).Return(policy, nil)
				env.client.EXPECT().WaitForNFSFilesystemAccessPolicyStatus(gomock.Any(), 123, 456, linodego.NFSAccessPolicyStatusActive).Return(policy, nil)
			},
		},
		{
			name: "is idempotent when node already allowed",
			request: &csi.ControllerPublishVolumeRequest{
				VolumeId:         testVolumeID,
				NodeId:           "202",
				VolumeCapability: mountCapability(csi.VolumeCapability_AccessMode_MULTI_NODE_MULTI_WRITER),
			},
			setup: func(env controllerTestEnv) {
				env.client.EXPECT().GetNFSFilesystemAccessPolicy(gomock.Any(), 123, 456).Return(&linodego.NFSFilesystemAccessPolicy{FilesystemID: 456, Enabled: true, LinodeACL: testLinodeACL(101, 202)}, nil)
			},
		},
		{
			name: "enables policy without duplicating existing node",
			request: &csi.ControllerPublishVolumeRequest{
				VolumeId:         testVolumeID,
				NodeId:           "202",
				VolumeCapability: mountCapability(csi.VolumeCapability_AccessMode_MULTI_NODE_MULTI_WRITER),
			},
			setup: func(env controllerTestEnv) {
				policy := &linodego.NFSFilesystemAccessPolicy{
					FilesystemID: 456,
					Label:        "policy-a",
					Enabled:      false,
					LinodeACL:    testLinodeACL(101, 202),
					SquashPolicy: linodego.NFSSquashPolicyNone,
					Protocols:    []linodego.NFSProtocolVersion{linodego.NFSProtocolVersionV4},
				}
				env.client.EXPECT().GetNFSFilesystemAccessPolicy(gomock.Any(), 123, 456).Return(policy, nil)
				env.client.EXPECT().UpdateNFSFilesystemAccessPolicy(gomock.Any(), 123, 456, gomock.Eq(testFilesystemPolicyUpdate(true, new(false), []int{101, 202}, linodego.NFSSquashPolicyNone))).Return(policy, nil)
				env.client.EXPECT().WaitForNFSFilesystemAccessPolicyStatus(gomock.Any(), 123, 456, linodego.NFSAccessPolicyStatusActive).Return(policy, nil)
			},
		},
		{
			name: "disables inheritance even when the node is already listed",
			request: &csi.ControllerPublishVolumeRequest{
				VolumeId:         testVolumeID,
				NodeId:           "202",
				VolumeCapability: mountCapability(csi.VolumeCapability_AccessMode_MULTI_NODE_MULTI_WRITER),
			},
			setup: func(env controllerTestEnv) {
				policy := &linodego.NFSFilesystemAccessPolicy{
					FilesystemID: 456,
					Label:        "policy-a",
					Enabled:      true,
					Inherit:      true,
					LinodeACL:    testLinodeACL(101, 202),
					SquashPolicy: linodego.NFSSquashPolicyRootSquash,
					Protocols:    []linodego.NFSProtocolVersion{linodego.NFSProtocolVersionV4},
				}
				active := *policy
				active.Inherit = false
				gomock.InOrder(
					env.client.EXPECT().GetNFSFilesystemAccessPolicy(gomock.Any(), 123, 456).Return(policy, nil),
					env.client.EXPECT().UpdateNFSFilesystemAccessPolicy(gomock.Any(), 123, 456, gomock.Eq(testFilesystemPolicyUpdate(true, new(false), []int{101, 202}, linodego.NFSSquashPolicyRootSquash))).Return(&active, nil),
					env.client.EXPECT().WaitForNFSFilesystemAccessPolicyStatus(gomock.Any(), 123, 456, linodego.NFSAccessPolicyStatusActive).Return(&active, nil),
				)
			},
		},
		{
			name: "returns aborted while another policy mutation is in progress",
			request: &csi.ControllerPublishVolumeRequest{
				VolumeId:         testVolumeID,
				NodeId:           "202",
				VolumeCapability: mountCapability(csi.VolumeCapability_AccessMode_MULTI_NODE_MULTI_WRITER),
			},
			setup: func(env controllerTestEnv) {
				env.server.volumeLocks.TryAcquire(testVolumeID)
			},
			wantCode: codes.Aborted,
		},
		{
			name: "rejects malformed node id",
			request: &csi.ControllerPublishVolumeRequest{
				VolumeId:         testVolumeID,
				NodeId:           "node-a",
				VolumeCapability: mountCapability(csi.VolumeCapability_AccessMode_MULTI_NODE_MULTI_WRITER),
			},
			wantCode: codes.InvalidArgument,
		},
		{
			name:    "maps cancellation while reading the policy",
			request: &csi.ControllerPublishVolumeRequest{VolumeId: testVolumeID, NodeId: "202", VolumeCapability: mountCapability(csi.VolumeCapability_AccessMode_MULTI_NODE_MULTI_WRITER)},
			setup: func(env controllerTestEnv) {
				env.client.EXPECT().GetNFSFilesystemAccessPolicy(gomock.Any(), 123, 456).Return(nil, errInterrupted)
			},
			wantCode: codes.Canceled,
		},
		{
			name:    "maps cancellation while updating the policy",
			request: &csi.ControllerPublishVolumeRequest{VolumeId: testVolumeID, NodeId: "202", VolumeCapability: mountCapability(csi.VolumeCapability_AccessMode_MULTI_NODE_MULTI_WRITER)},
			setup: func(env controllerTestEnv) {
				env.client.EXPECT().GetNFSFilesystemAccessPolicy(gomock.Any(), 123, 456).Return(&linodego.NFSFilesystemAccessPolicy{}, nil)
				env.client.EXPECT().UpdateNFSFilesystemAccessPolicy(gomock.Any(), 123, 456, gomock.Any()).Return(nil, errInterrupted)
			},
			wantCode: codes.Canceled,
		},
		{
			name:    "maps cancellation while waiting for the policy",
			request: &csi.ControllerPublishVolumeRequest{VolumeId: testVolumeID, NodeId: "202", VolumeCapability: mountCapability(csi.VolumeCapability_AccessMode_MULTI_NODE_MULTI_WRITER)},
			setup: func(env controllerTestEnv) {
				env.client.EXPECT().GetNFSFilesystemAccessPolicy(gomock.Any(), 123, 456).Return(&linodego.NFSFilesystemAccessPolicy{}, nil)
				env.client.EXPECT().UpdateNFSFilesystemAccessPolicy(gomock.Any(), 123, 456, gomock.Any()).Return(&linodego.NFSFilesystemAccessPolicy{}, nil)
				env.client.EXPECT().WaitForNFSFilesystemAccessPolicyStatus(gomock.Any(), 123, 456, linodego.NFSAccessPolicyStatusActive).Return(nil, errInterrupted)
			},
			wantCode: codes.Canceled,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			env := newControllerTestEnv(t)
			if tt.setup != nil {
				tt.setup(env)
			}

			_, err := env.server.ControllerPublishVolume(rpcContext(t, tt.wantCode), tt.request)
			if status.Code(err) != tt.wantCode {
				t.Fatalf("ControllerPublishVolume() code = %v, want %v", status.Code(err), tt.wantCode)
			}
		})
	}
}

func TestControllerUnpublishVolume(t *testing.T) {
	tests := []struct {
		name     string
		request  *csi.ControllerUnpublishVolumeRequest
		setup    func(controllerTestEnv)
		wantCode codes.Code
	}{
		{
			name:    "removes only target node",
			request: &csi.ControllerUnpublishVolumeRequest{VolumeId: testVolumeID, NodeId: "202"},
			setup: func(env controllerTestEnv) {
				policy := &linodego.NFSFilesystemAccessPolicy{
					FilesystemID: 456,
					Label:        "policy-a",
					Enabled:      true,
					LinodeACL:    testLinodeACL(101, 202, 303),
					SquashPolicy: linodego.NFSSquashPolicyRootSquash,
					Protocols:    []linodego.NFSProtocolVersion{linodego.NFSProtocolVersionV4},
				}
				env.client.EXPECT().GetNFSFilesystemAccessPolicy(gomock.Any(), 123, 456).Return(policy, nil)
				env.client.EXPECT().UpdateNFSFilesystemAccessPolicy(gomock.Any(), 123, 456, gomock.Eq(testFilesystemPolicyUpdate(true, nil, []int{101, 303}, linodego.NFSSquashPolicyRootSquash))).Return(policy, nil)
				env.client.EXPECT().WaitForNFSFilesystemAccessPolicyStatus(gomock.Any(), 123, 456, linodego.NFSAccessPolicyStatusActive).Return(policy, nil)
			},
		},
		{
			name:    "last detach from enabled policy inherits Space access",
			request: &csi.ControllerUnpublishVolumeRequest{VolumeId: testVolumeID, NodeId: "202"},
			setup: func(env controllerTestEnv) {
				policy := &linodego.NFSFilesystemAccessPolicy{
					FilesystemID: 456,
					Enabled:      true,
					LinodeACL:    testLinodeACL(202),
					SquashPolicy: linodego.NFSSquashPolicyRootSquash,
					Protocols:    []linodego.NFSProtocolVersion{linodego.NFSProtocolVersionV4},
					Status:       linodego.NFSAccessPolicyStatusActive,
				}
				want := testFilesystemPolicyUpdate(true, new(true), []int{}, policy.SquashPolicy)
				active := *policy
				active.Inherit = true
				active.LinodeACL = nil
				gomock.InOrder(
					env.client.EXPECT().GetNFSFilesystemAccessPolicy(gomock.Any(), 123, 456).Return(policy, nil),
					env.client.EXPECT().UpdateNFSFilesystemAccessPolicy(gomock.Any(), 123, 456, want).Return(nil, nil),
					env.client.EXPECT().WaitForNFSFilesystemAccessPolicyStatus(gomock.Any(), 123, 456, linodego.NFSAccessPolicyStatusActive).Return(&active, nil),
				)
			},
		},
		{
			name:    "is idempotent when node is already absent",
			request: &csi.ControllerUnpublishVolumeRequest{VolumeId: testVolumeID, NodeId: "202"},
			setup: func(env controllerTestEnv) {
				env.client.EXPECT().GetNFSFilesystemAccessPolicy(gomock.Any(), 123, 456).Return(&linodego.NFSFilesystemAccessPolicy{FilesystemID: 456, Enabled: true, LinodeACL: testLinodeACL(101, 303)}, nil)
			},
		},
		{
			name:    "returns aborted while another policy mutation is in progress",
			request: &csi.ControllerUnpublishVolumeRequest{VolumeId: testVolumeID, NodeId: "202"},
			setup: func(env controllerTestEnv) {
				env.server.volumeLocks.TryAcquire(testVolumeID)
			},
			wantCode: codes.Aborted,
		},
		{
			name:    "empty node id is success",
			request: &csi.ControllerUnpublishVolumeRequest{VolumeId: testVolumeID},
		},
		{
			name:    "not found is success",
			request: &csi.ControllerUnpublishVolumeRequest{VolumeId: testVolumeID, NodeId: "202"},
			setup: func(env controllerTestEnv) {
				env.client.EXPECT().GetNFSFilesystemAccessPolicy(gomock.Any(), 123, 456).Return(nil, linodeAPIError(http.StatusNotFound))
			},
		},
		{
			name:    "maps cancellation while reading the policy",
			request: &csi.ControllerUnpublishVolumeRequest{VolumeId: testVolumeID, NodeId: "202"},
			setup: func(env controllerTestEnv) {
				env.client.EXPECT().GetNFSFilesystemAccessPolicy(gomock.Any(), 123, 456).Return(nil, errInterrupted)
			},
			wantCode: codes.Canceled,
		},
		{
			name:    "maps cancellation while updating the policy",
			request: &csi.ControllerUnpublishVolumeRequest{VolumeId: testVolumeID, NodeId: "202"},
			setup: func(env controllerTestEnv) {
				env.client.EXPECT().GetNFSFilesystemAccessPolicy(gomock.Any(), 123, 456).Return(&linodego.NFSFilesystemAccessPolicy{Enabled: true, LinodeACL: testLinodeACL(202)}, nil)
				env.client.EXPECT().UpdateNFSFilesystemAccessPolicy(gomock.Any(), 123, 456, gomock.Any()).Return(nil, errInterrupted)
			},
			wantCode: codes.Canceled,
		},
		{
			name:    "maps cancellation while waiting for the policy",
			request: &csi.ControllerUnpublishVolumeRequest{VolumeId: testVolumeID, NodeId: "202"},
			setup: func(env controllerTestEnv) {
				policy := &linodego.NFSFilesystemAccessPolicy{Enabled: true, LinodeACL: testLinodeACL(202)}
				env.client.EXPECT().GetNFSFilesystemAccessPolicy(gomock.Any(), 123, 456).Return(policy, nil)
				env.client.EXPECT().UpdateNFSFilesystemAccessPolicy(gomock.Any(), 123, 456, gomock.Any()).Return(policy, nil)
				env.client.EXPECT().WaitForNFSFilesystemAccessPolicyStatus(gomock.Any(), 123, 456, linodego.NFSAccessPolicyStatusActive).Return(nil, errInterrupted)
			},
			wantCode: codes.Canceled,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			env := newControllerTestEnv(t)
			if tt.setup != nil {
				tt.setup(env)
			}

			_, err := env.server.ControllerUnpublishVolume(rpcContext(t, tt.wantCode), tt.request)
			if status.Code(err) != tt.wantCode {
				t.Fatalf("ControllerUnpublishVolume() code = %v, want %v", status.Code(err), tt.wantCode)
			}
		})
	}
}

func TestValidateVolumeCapabilities(t *testing.T) {
	tests := []struct {
		name     string
		request  *csi.ValidateVolumeCapabilitiesRequest
		setup    func(controllerTestEnv)
		wantCode codes.Code
		assert   func(t *testing.T, response *csi.ValidateVolumeCapabilitiesResponse)
	}{
		{
			name:     "empty volume id is invalid argument",
			request:  &csi.ValidateVolumeCapabilitiesRequest{},
			wantCode: codes.InvalidArgument,
		},
		{
			name:     "malformed volume id is not found without API call",
			request:  &csi.ValidateVolumeCapabilitiesRequest{VolumeId: "not-a-volume-handle"},
			wantCode: codes.NotFound,
		},
		{
			name: "whitespace volume id is not found without API call",
			request: &csi.ValidateVolumeCapabilitiesRequest{
				VolumeId:           " ",
				VolumeCapabilities: []*csi.VolumeCapability{mountCapability(csi.VolumeCapability_AccessMode_MULTI_NODE_MULTI_WRITER)},
			},
			wantCode: codes.NotFound,
		},
		{
			name:     "requires capabilities",
			request:  &csi.ValidateVolumeCapabilitiesRequest{VolumeId: testVolumeID},
			wantCode: codes.InvalidArgument,
		},
		{
			name: "returns message for unsupported capability",
			request: &csi.ValidateVolumeCapabilitiesRequest{
				VolumeId: testVolumeID,
				VolumeCapabilities: []*csi.VolumeCapability{{
					AccessType: &csi.VolumeCapability_Block{},
					AccessMode: &csi.VolumeCapability_AccessMode{Mode: csi.VolumeCapability_AccessMode_MULTI_NODE_MULTI_WRITER},
				}},
			},
			assert: func(t *testing.T, response *csi.ValidateVolumeCapabilitiesResponse) {
				t.Helper()
				if response.GetConfirmed() != nil {
					t.Fatalf("expected nil confirmed, got %#v", response.GetConfirmed())
				}
				if response.GetMessage() == "" {
					t.Fatal("expected validation message")
				}
			},
		},
		{
			name: "missing volume is not found",
			request: &csi.ValidateVolumeCapabilitiesRequest{
				VolumeId:           testVolumeID,
				VolumeCapabilities: []*csi.VolumeCapability{mountCapability(csi.VolumeCapability_AccessMode_MULTI_NODE_MULTI_WRITER)},
			},
			setup: func(env controllerTestEnv) {
				env.client.EXPECT().GetNFSFilesystemInSpace(gomock.Any(), 123, 456).Return(nil, linodeAPIError(http.StatusNotFound))
			},
			wantCode: codes.NotFound,
		},
		{
			name: "confirms supported mount",
			request: &csi.ValidateVolumeCapabilitiesRequest{
				VolumeId:           testVolumeID,
				VolumeCapabilities: []*csi.VolumeCapability{mountCapability(csi.VolumeCapability_AccessMode_MULTI_NODE_MULTI_WRITER)},
			},
			setup: func(env controllerTestEnv) {
				env.client.EXPECT().GetNFSFilesystemInSpace(gomock.Any(), 123, 456).Return(&linodego.NFSFilesystem{
					ID:              456,
					SpaceID:         123,
					Region:          "us-east",
					MountTargetFQDN: new("prod-7b.nfs.us-east.linode.com:/pvc-abc-1c8"),
				}, nil)
			},
			assert: func(t *testing.T, response *csi.ValidateVolumeCapabilitiesResponse) {
				t.Helper()
				if response.GetConfirmed() == nil {
					t.Fatal("expected confirmed capabilities")
				}
				if !reflect.DeepEqual(response.GetConfirmed().GetVolumeCapabilities(), []*csi.VolumeCapability{mountCapability(csi.VolumeCapability_AccessMode_MULTI_NODE_MULTI_WRITER)}) {
					t.Fatalf("unexpected confirmed capabilities %#v", response.GetConfirmed().GetVolumeCapabilities())
				}
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			env := newControllerTestEnv(t)
			if tt.setup != nil {
				tt.setup(env)
			}

			response, err := env.server.ValidateVolumeCapabilities(context.Background(), tt.request)
			if status.Code(err) != tt.wantCode {
				t.Fatalf("ValidateVolumeCapabilities() code = %v, want %v", status.Code(err), tt.wantCode)
			}
			if tt.wantCode != codes.OK {
				return
			}
			if tt.assert != nil {
				tt.assert(t, response)
			}
		})
	}
}

func TestControllerGetVolume(t *testing.T) {
	tests := []struct {
		name     string
		request  *csi.ControllerGetVolumeRequest
		setup    func(controllerTestEnv)
		wantCode codes.Code
		assert   func(t *testing.T, response *csi.ControllerGetVolumeResponse)
	}{
		{
			name:     "requires volume id",
			request:  &csi.ControllerGetVolumeRequest{},
			wantCode: codes.InvalidArgument,
		},
		{
			name:    "returns filesystem metadata",
			request: &csi.ControllerGetVolumeRequest{VolumeId: testVolumeID},
			setup: func(env controllerTestEnv) {
				env.client.EXPECT().GetNFSFilesystemInSpace(gomock.Any(), 123, 456).Return(&linodego.NFSFilesystem{
					ID:              456,
					SpaceID:         123,
					Region:          "us-east",
					MountTargetFQDN: new("prod-7b.nfs.us-east.linode.com:/pvc-abc-1c8"),
				}, nil)
				env.client.EXPECT().GetNFSFilesystemAccessPolicy(gomock.Any(), 123, 456).Return(&linodego.NFSFilesystemAccessPolicy{
					FilesystemID: 456,
					Enabled:      true,
					LinodeACL:    testLinodeACL(202, 303),
				}, nil)
			},
			assert: func(t *testing.T, response *csi.ControllerGetVolumeResponse) {
				t.Helper()
				if response.GetVolume().GetVolumeId() != testVolumeID {
					t.Fatalf("unexpected volume id %q", response.GetVolume().GetVolumeId())
				}
				if response.GetStatus() == nil {
					t.Fatal("expected volume status")
				}
				if !reflect.DeepEqual(response.GetStatus().GetPublishedNodeIds(), []string{"202", "303"}) {
					t.Fatalf("unexpected published node ids %#v", response.GetStatus().GetPublishedNodeIds())
				}
			},
		},
		{
			name:    "omits published nodes when policy disabled",
			request: &csi.ControllerGetVolumeRequest{VolumeId: testVolumeID},
			setup: func(env controllerTestEnv) {
				env.client.EXPECT().GetNFSFilesystemInSpace(gomock.Any(), 123, 456).Return(&linodego.NFSFilesystem{
					ID:              456,
					SpaceID:         123,
					Region:          "us-east",
					MountTargetFQDN: new("prod-7b.nfs.us-east.linode.com:/pvc-abc-1c8"),
				}, nil)
				env.client.EXPECT().GetNFSFilesystemAccessPolicy(gomock.Any(), 123, 456).Return(&linodego.NFSFilesystemAccessPolicy{
					FilesystemID: 456,
					Enabled:      false,
					LinodeACL:    testLinodeACL(202, 303),
				}, nil)
			},
			assert: func(t *testing.T, response *csi.ControllerGetVolumeResponse) {
				t.Helper()
				if response.GetStatus() == nil {
					t.Fatal("expected volume status")
				}
				if len(response.GetStatus().GetPublishedNodeIds()) != 0 {
					t.Fatalf("expected no published node ids, got %#v", response.GetStatus().GetPublishedNodeIds())
				}
			},
		},
		{
			name:    "maps cancellation while reading the filesystem",
			request: &csi.ControllerGetVolumeRequest{VolumeId: testVolumeID},
			setup: func(env controllerTestEnv) {
				env.client.EXPECT().GetNFSFilesystemInSpace(gomock.Any(), 123, 456).Return(nil, errInterrupted)
			},
			wantCode: codes.Canceled,
		},
		{
			name:    "maps cancellation while reading the policy",
			request: &csi.ControllerGetVolumeRequest{VolumeId: testVolumeID},
			setup: func(env controllerTestEnv) {
				env.client.EXPECT().GetNFSFilesystemInSpace(gomock.Any(), 123, 456).Return(&linodego.NFSFilesystem{ID: 456, SpaceID: 123, Region: "us-east", MountTargetFQDN: new("prod-7b.nfs.us-east.linode.com:/pvc-abc-1c8")}, nil)
				env.client.EXPECT().GetNFSFilesystemAccessPolicy(gomock.Any(), 123, 456).Return(nil, errInterrupted)
			},
			wantCode: codes.Canceled,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			env := newControllerTestEnv(t)
			if tt.setup != nil {
				tt.setup(env)
			}

			response, err := env.server.ControllerGetVolume(rpcContext(t, tt.wantCode), tt.request)
			if status.Code(err) != tt.wantCode {
				t.Fatalf("ControllerGetVolume() code = %v, want %v", status.Code(err), tt.wantCode)
			}
			if tt.wantCode != codes.OK {
				return
			}
			if tt.assert != nil {
				tt.assert(t, response)
			}
		})
	}
}

func TestControllerGetCapabilities(t *testing.T) {
	tests := []struct {
		name     string
		caps     []*csi.ControllerServiceCapability
		wantCaps []*csi.ControllerServiceCapability
	}{
		{
			name: "returns configured capabilities",
			caps: []*csi.ControllerServiceCapability{
				{Type: &csi.ControllerServiceCapability_Rpc{Rpc: &csi.ControllerServiceCapability_RPC{Type: csi.ControllerServiceCapability_RPC_CREATE_DELETE_VOLUME}}},
				{Type: &csi.ControllerServiceCapability_Rpc{Rpc: &csi.ControllerServiceCapability_RPC{Type: csi.ControllerServiceCapability_RPC_PUBLISH_UNPUBLISH_VOLUME}}},
				{Type: &csi.ControllerServiceCapability_Rpc{Rpc: &csi.ControllerServiceCapability_RPC{Type: csi.ControllerServiceCapability_RPC_GET_VOLUME}}},
				{Type: &csi.ControllerServiceCapability_Rpc{Rpc: &csi.ControllerServiceCapability_RPC{Type: csi.ControllerServiceCapability_RPC_EXPAND_VOLUME}}},
				{Type: &csi.ControllerServiceCapability_Rpc{Rpc: &csi.ControllerServiceCapability_RPC{Type: csi.ControllerServiceCapability_RPC_CREATE_DELETE_SNAPSHOT}}},
			},
			wantCaps: []*csi.ControllerServiceCapability{
				{Type: &csi.ControllerServiceCapability_Rpc{Rpc: &csi.ControllerServiceCapability_RPC{Type: csi.ControllerServiceCapability_RPC_CREATE_DELETE_VOLUME}}},
				{Type: &csi.ControllerServiceCapability_Rpc{Rpc: &csi.ControllerServiceCapability_RPC{Type: csi.ControllerServiceCapability_RPC_PUBLISH_UNPUBLISH_VOLUME}}},
				{Type: &csi.ControllerServiceCapability_Rpc{Rpc: &csi.ControllerServiceCapability_RPC{Type: csi.ControllerServiceCapability_RPC_GET_VOLUME}}},
				{Type: &csi.ControllerServiceCapability_Rpc{Rpc: &csi.ControllerServiceCapability_RPC{Type: csi.ControllerServiceCapability_RPC_EXPAND_VOLUME}}},
				{Type: &csi.ControllerServiceCapability_Rpc{Rpc: &csi.ControllerServiceCapability_RPC{Type: csi.ControllerServiceCapability_RPC_CREATE_DELETE_SNAPSHOT}}},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := &ControllerServer{driver: &LinodeDriver{controllerCaps: tt.caps}}

			response, err := server.ControllerGetCapabilities(context.Background(), &csi.ControllerGetCapabilitiesRequest{})
			if err != nil {
				t.Fatalf("ControllerGetCapabilities() error = %v", err)
			}
			if !reflect.DeepEqual(response.GetCapabilities(), tt.wantCaps) {
				t.Fatalf("ControllerGetCapabilities() = %#v, want %#v", response.GetCapabilities(), tt.wantCaps)
			}
		})
	}
}

func TestControllerExpandVolume(t *testing.T) {
	tests := []struct {
		name              string
		request           *csi.ControllerExpandVolumeRequest
		setup             func(controllerTestEnv)
		wantCode          codes.Code
		wantCapacityBytes int64
		wantMessage       string
	}{
		{
			name: "increases the root quota capacity",
			request: &csi.ControllerExpandVolumeRequest{
				VolumeId:      testVolumeID,
				CapacityRange: &csi.CapacityRange{RequiredBytes: 2048},
			},
			setup: func(env controllerTestEnv) {
				listQuotas := env.client.EXPECT().ListNFSQuotas(gomock.Any(), 123, 456, nil).Return([]linodego.NFSQuota{
					{ID: 789, FilesystemID: 456, Path: "/user-data", MaxCapacityBytes: new(int64(512))},
					{ID: 890, FilesystemID: 456, Path: "/", IsRoot: true, MaxCapacityBytes: new(int64(1024))},
				}, nil)
				updateQuota := env.client.EXPECT().UpdateNFSFilesystem(
					gomock.Any(),
					123,
					456,
					gomock.Eq(linodego.NFSFilesystemUpdateOptions{MaxCapacityBytes: new(int64(2048))}),
				).Return(&linodego.NFSFilesystem{SpaceID: 890, ID: 456, MaxCapacityBytes: int64(2048)}, nil)
				gomock.InOrder(listQuotas, updateQuota)
			},
			wantCapacityBytes: 2048,
		},
		{
			name: "equal capacity succeeds without changing the quota",
			request: &csi.ControllerExpandVolumeRequest{
				VolumeId:      testVolumeID,
				CapacityRange: &csi.CapacityRange{RequiredBytes: 1024},
			},
			setup: func(env controllerTestEnv) {
				env.client.EXPECT().ListNFSQuotas(gomock.Any(), 123, 456, nil).Return([]linodego.NFSQuota{
					{ID: 890, FilesystemID: 456, Path: "/", IsRoot: true, MaxCapacityBytes: new(int64(1024))},
				}, nil)
			},
			wantCapacityBytes: 1024,
		},
		{
			name: "smaller required capacity is a no-op",
			request: &csi.ControllerExpandVolumeRequest{
				VolumeId:      testVolumeID,
				CapacityRange: &csi.CapacityRange{RequiredBytes: 512},
			},
			setup: func(env controllerTestEnv) {
				env.client.EXPECT().ListNFSQuotas(gomock.Any(), 123, 456, nil).Return([]linodego.NFSQuota{
					{ID: 890, FilesystemID: 456, Path: "/", IsRoot: true, MaxCapacityBytes: new(int64(1024))},
				}, nil)
			},
			wantCapacityBytes: 1024,
		},
		{
			name: "capacity above the requested limit is rejected",
			request: &csi.ControllerExpandVolumeRequest{
				VolumeId:      testVolumeID,
				CapacityRange: &csi.CapacityRange{RequiredBytes: 256, LimitBytes: 512},
			},
			setup: func(env controllerTestEnv) {
				env.client.EXPECT().ListNFSQuotas(gomock.Any(), 123, 456, nil).Return([]linodego.NFSQuota{
					{ID: 890, FilesystemID: 456, Path: "/", IsRoot: true, MaxCapacityBytes: new(int64(1024))},
				}, nil)
			},
			wantCode:    codes.InvalidArgument,
			wantMessage: "smaller than the current root quota capacity",
		},
		{
			name: "API rejection is returned to the caller",
			request: &csi.ControllerExpandVolumeRequest{
				VolumeId:      testVolumeID,
				CapacityRange: &csi.CapacityRange{RequiredBytes: 2048},
			},
			setup: func(env controllerTestEnv) {
				env.client.EXPECT().ListNFSQuotas(gomock.Any(), 123, 456, nil).Return([]linodego.NFSQuota{
					{ID: 890, FilesystemID: 456, Path: "/", IsRoot: true, MaxCapacityBytes: new(int64(1024))},
				}, nil)
				env.client.EXPECT().UpdateNFSFilesystem(
					gomock.Any(),
					123,
					456,
					gomock.Eq(linodego.NFSFilesystemUpdateOptions{MaxCapacityBytes: new(int64(2048))}),
				).Return(nil, &linodego.Error{
					Code:    http.StatusUnprocessableEntity,
					Message: "requested capacity exceeds the customer-manageable limit",
				})
			},
			wantCode:    codes.InvalidArgument,
			wantMessage: "requested capacity exceeds the customer-manageable limit",
		},
		{
			name:     "volume ID is required",
			request:  &csi.ControllerExpandVolumeRequest{CapacityRange: &csi.CapacityRange{RequiredBytes: 2048}},
			wantCode: codes.InvalidArgument,
		},
		{
			name:    "maps cancellation while listing quotas",
			request: &csi.ControllerExpandVolumeRequest{VolumeId: testVolumeID, CapacityRange: &csi.CapacityRange{RequiredBytes: 2048}},
			setup: func(env controllerTestEnv) {
				env.client.EXPECT().ListNFSQuotas(gomock.Any(), 123, 456, nil).Return(nil, errInterrupted)
			},
			wantCode: codes.Canceled,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			env := newControllerTestEnv(t)
			if tt.setup != nil {
				tt.setup(env)
			}

			response, err := env.server.ControllerExpandVolume(rpcContext(t, tt.wantCode), tt.request)
			if got := status.Code(err); got != tt.wantCode {
				t.Fatalf("ControllerExpandVolume() code = %v, want %v (err = %v)", got, tt.wantCode, err)
			}
			if err != nil {
				if tt.wantMessage != "" && !strings.Contains(status.Convert(err).Message(), tt.wantMessage) {
					t.Fatalf("ControllerExpandVolume() error = %q, want it to contain %q", status.Convert(err).Message(), tt.wantMessage)
				}
				return
			}
			if response.GetCapacityBytes() != tt.wantCapacityBytes {
				t.Fatalf("ControllerExpandVolume() capacity = %d, want %d", response.GetCapacityBytes(), tt.wantCapacityBytes)
			}
			if response.GetNodeExpansionRequired() {
				t.Fatal("ControllerExpandVolume() requested node expansion, want false")
			}
		})
	}
}

// TODO: Restore CSI snapshot tests when upstream linodego exposes the NFS snapshot API.
/*
func TestControllerServerCreateSnapshot(t *testing.T) {
	snapshotListOptions := &linodego.ListOptions{
		PageOptions: &linodego.PageOptions{},
		PageSize:    linodeclient.DefaultListPageSize,
	}
	filesystemListOptions := &linodego.ListOptions{
		PageOptions: &linodego.PageOptions{},
		PageSize:    linodeclient.DefaultListPageSize,
	}
	tests := []struct {
		name         string
		request      *csi.CreateSnapshotRequest
		wantResponse *csi.CreateSnapshotResponse
		setup        func(controllerTestEnv)
		wantErr      error
	}{
		{
			name: "creates a snapshot successfully",
			request: &csi.CreateSnapshotRequest{
				SourceVolumeId: testVolumeID,
				Name:           testVolumeID,
			},
			wantResponse: &csi.CreateSnapshotResponse{
				Snapshot: &csi.Snapshot{
					SizeBytes:      1000,
					SnapshotId:     "123/456/789",
					SourceVolumeId: testVolumeID,
					CreationTime:   timestamppb.New(*timestamp),
					ReadyToUse:     true,
				},
			},
			setup: func(env controllerTestEnv) {
				env.client.EXPECT().ListNFSSnapshots(gomock.Any(), 123, 456, gomock.Eq(snapshotListOptions)).Return(nil, nil)
				env.client.EXPECT().ListNFSFilesystems(gomock.Any(), 123, gomock.Eq(filesystemListOptions)).
					Return([]linodego.NFSFilesystem{{ID: 456, SpaceID: 123}}, nil)
				env.client.EXPECT().CreateNFSSnapshot(gomock.Any(), 123, 456, linodego.NFSSnapshotCreateOptions{Label: testVolumeID}).
					Return(&linodego.NFSSnapshot{
						Status:    linodego.NFSSnapshotStatusCreating,
						Created:   timestamp,
						ID:        789,
						SizeBytes: 1000,
					}, nil)
				env.client.EXPECT().WaitForNFSSnapshotStatus(gomock.Any(), 123, 456, 789, linodego.NFSSnapshotStatusActive).
					Return(&linodego.NFSSnapshot{
						Status:    linodego.NFSSnapshotStatusActive,
						Created:   timestamp,
						ID:        789,
						SizeBytes: 1000,
					}, nil)
			},
		},
		{
			name: "source filesystem not found",
			request: &csi.CreateSnapshotRequest{
				SourceVolumeId: testVolumeID,
				Name:           testVolumeID,
			},
			wantErr: linodeError(context.Background(), linodeAPIError(http.StatusNotFound), "list NFS snapshots"),
			setup: func(env controllerTestEnv) {
				env.client.EXPECT().ListNFSSnapshots(gomock.Any(), 123, 456, gomock.Eq(snapshotListOptions)).
					Return(nil, linodeAPIError(http.StatusNotFound))
			},
		},
		{
			name: "returns an existing same-source snapshot",
			request: &csi.CreateSnapshotRequest{
				SourceVolumeId: testVolumeID,
				Name:           "snapshot-abc",
			},
			wantResponse: &csi.CreateSnapshotResponse{
				Snapshot: &csi.Snapshot{
					SizeBytes:      2000,
					SnapshotId:     "123/456/790",
					SourceVolumeId: testVolumeID,
					CreationTime:   timestamppb.New(*timestamp),
					ReadyToUse:     true,
				},
			},
			setup: func(env controllerTestEnv) {
				env.client.EXPECT().ListNFSSnapshots(gomock.Any(), 123, 456, gomock.Eq(snapshotListOptions)).
					Return([]linodego.NFSSnapshot{
						{ID: 789, Label: "another-snapshot", Status: linodego.NFSSnapshotStatusActive, Created: timestamp, SizeBytes: 1000},
						{ID: 790, Label: "snapshot-abc", Status: linodego.NFSSnapshotStatusActive, Created: timestamp, SizeBytes: 2000},
					}, nil)
			},
		},
		{
			name: "reconciles a conflict using the lowercase snapshot label",
			request: &csi.CreateSnapshotRequest{
				SourceVolumeId: testVolumeID,
				Name:           "Sanity-TEST-Snapshot",
			},
			wantResponse: &csi.CreateSnapshotResponse{
				Snapshot: &csi.Snapshot{
					SizeBytes:      2000,
					SnapshotId:     "123/456/790",
					SourceVolumeId: testVolumeID,
					CreationTime:   timestamppb.New(*timestamp),
					ReadyToUse:     true,
				},
			},
			setup: func(env controllerTestEnv) {
				env.client.EXPECT().ListNFSSnapshots(gomock.Any(), 123, 456, gomock.Eq(snapshotListOptions)).Return(nil, nil)
				env.client.EXPECT().ListNFSFilesystems(gomock.Any(), 123, gomock.Eq(filesystemListOptions)).
					Return([]linodego.NFSFilesystem{{ID: 456, SpaceID: 123}}, nil)
				env.client.EXPECT().CreateNFSSnapshot(gomock.Any(), 123, 456, linodego.NFSSnapshotCreateOptions{Label: "sanity-test-snapshot"}).
					Return(nil, linodeAPIError(http.StatusConflict))
				env.client.EXPECT().ListNFSSnapshots(gomock.Any(), 123, 456, gomock.Eq(snapshotListOptions)).
					Return([]linodego.NFSSnapshot{
						{ID: 790, Label: "sanity-test-snapshot", Status: linodego.NFSSnapshotStatusActive, Created: timestamp, SizeBytes: 2000},
					}, nil)
			},
		},
		{
			name: "rejects a snapshot name that belongs to another source volume",
			request: &csi.CreateSnapshotRequest{
				SourceVolumeId: "321/654",
				Name:           "snapshot-abc",
			},
			wantErr: status.Error(codes.AlreadyExists, `NFS snapshot "snapshot-abc" already exists with a different source volume`),
			setup: func(env controllerTestEnv) {
				env.client.EXPECT().ListNFSSnapshots(gomock.Any(), 321, 654, gomock.Eq(snapshotListOptions)).Return(nil, nil)
				env.client.EXPECT().ListNFSFilesystems(gomock.Any(), 321, gomock.Eq(filesystemListOptions)).
					Return([]linodego.NFSFilesystem{
						{ID: 654, SpaceID: 321},
						{ID: 987, SpaceID: 321},
					}, nil)
				env.client.EXPECT().ListNFSSnapshots(gomock.Any(), 321, 987, gomock.Eq(snapshotListOptions)).Return([]linodego.NFSSnapshot{
					{ID: 790, Label: "snapshot-abc"},
				}, nil)
			},
		},
		{
			name: "api error on snapshot creation",
			request: &csi.CreateSnapshotRequest{
				SourceVolumeId: testVolumeID,
				Name:           testVolumeID,
			},
			wantErr: linodeError(context.Background(), &linodego.Error{Code: http.StatusBadGateway}, "create NFS snapshot"),
			setup: func(env controllerTestEnv) {
				env.client.EXPECT().ListNFSSnapshots(gomock.Any(), 123, 456, gomock.Eq(snapshotListOptions)).Return(nil, nil)
				env.client.EXPECT().ListNFSFilesystems(gomock.Any(), 123, gomock.Eq(filesystemListOptions)).
					Return([]linodego.NFSFilesystem{{ID: 456, SpaceID: 123}}, nil)
				env.client.EXPECT().CreateNFSSnapshot(gomock.Any(), 123, 456, linodego.NFSSnapshotCreateOptions{Label: testVolumeID}).
					Return(nil, &linodego.Error{Code: http.StatusBadGateway})
			},
		},
		{
			name:    "no snapshot name",
			request: &csi.CreateSnapshotRequest{SourceVolumeId: testVolumeID},
			wantErr: errNoSnapshotName,
		},
		{
			name:    "no source volume",
			request: &csi.CreateSnapshotRequest{Name: "snapshot-abc"},
			wantErr: errNoVolumeID,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			env := newControllerTestEnv(t)
			if tt.setup != nil {
				tt.setup(env)
			}

			response, err := env.server.CreateSnapshot(context.Background(), tt.request)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("ControllerCreateSnapshot() error = %v, want %v", err, tt.wantErr)
			}
			if !reflect.DeepEqual(response, tt.wantResponse) {
				t.Fatalf("ControllerCreateSnapshot() response = %v, want %v", response, tt.wantResponse)
			}
		})
	}
}

func TestControllerServerDeleteSnapshot(t *testing.T) {
	tests := []struct {
		name     string
		request  *csi.DeleteSnapshotRequest
		setup    func(controllerTestEnv)
		wantCode codes.Code
	}{
		{
			name:    "deletes a snapshot successfully",
			request: &csi.DeleteSnapshotRequest{SnapshotId: "123/456/789"},
			setup: func(env controllerTestEnv) {
				env.client.EXPECT().DeleteNFSSnapshot(gomock.Any(), 123, 456, 789).Return(nil)
			},
		},
		{
			name:     "no snapshot id",
			request:  &csi.DeleteSnapshotRequest{},
			wantCode: codes.InvalidArgument,
		},
		{
			name:    "malformed nonempty snapshot id is idempotent success",
			request: &csi.DeleteSnapshotRequest{SnapshotId: "reallyfakesnapshotid"},
		},
		{
			name:    "delete not found is idempotent success",
			request: &csi.DeleteSnapshotRequest{SnapshotId: "123/456/789"},
			setup: func(env controllerTestEnv) {
				env.client.EXPECT().DeleteNFSSnapshot(gomock.Any(), 123, 456, 789).Return(linodeAPIError(http.StatusNotFound))
			},
		},
		{
			name:     "delete conflict",
			request:  &csi.DeleteSnapshotRequest{SnapshotId: "123/456/789"},
			wantCode: codes.FailedPrecondition,
			setup: func(env controllerTestEnv) {
				env.client.EXPECT().DeleteNFSSnapshot(gomock.Any(), 123, 456, 789).Return(linodeAPIError(http.StatusConflict))
			},
		},
		{
			name:     "delete unavailable",
			request:  &csi.DeleteSnapshotRequest{SnapshotId: "123/456/789"},
			wantCode: codes.Unavailable,
			setup: func(env controllerTestEnv) {
				env.client.EXPECT().DeleteNFSSnapshot(gomock.Any(), 123, 456, 789).Return(linodeAPIError(http.StatusServiceUnavailable))
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			env := newControllerTestEnv(t)
			if tt.setup != nil {
				tt.setup(env)
			}

			response, err := env.server.DeleteSnapshot(context.Background(), tt.request)
			if status.Code(err) != tt.wantCode {
				t.Fatalf("DeleteSnapshot() code = %v, want %v (err = %v)", status.Code(err), tt.wantCode, err)
			}
			if tt.wantCode != codes.OK {
				return
			}
			if !reflect.DeepEqual(response, &csi.DeleteSnapshotResponse{}) {
				t.Fatalf("DeleteSnapshot() response = %#v, want empty response", response)
			}
		})
	}
}

func TestControllerServerListSnapshots(t *testing.T) {
	created := timestamp
	pageOptions := &linodego.ListOptions{
		PageOptions: &linodego.PageOptions{},
		PageSize:    linodeclient.DefaultListPageSize,
	}
	snapshot789 := linodego.NFSSnapshot{
		ID:           789,
		FilesystemID: 456,
		SpaceID:      123,
		Status:       linodego.NFSSnapshotStatusActive,
		Created:      created,
		SizeBytes:    1000,
	}
	snapshot790 := linodego.NFSSnapshot{
		ID:           790,
		FilesystemID: 456,
		SpaceID:      123,
		Status:       linodego.NFSSnapshotStatusCreating,
		Created:      created,
		SizeBytes:    2000,
	}
	tests := []struct {
		name         string
		request      *csi.ListSnapshotsRequest
		setup        func(controllerTestEnv)
		wantCode     codes.Code
		wantResponse *csi.ListSnapshotsResponse
	}{
		{
			name:    "snapshot id hit",
			request: &csi.ListSnapshotsRequest{SnapshotId: "123/456/789"},
			setup: func(env controllerTestEnv) {
				env.client.EXPECT().GetNFSSnapshot(gomock.Any(), 123, 456, 789).Return(&snapshot789, nil)
			},
			wantResponse: listSnapshotsResponse(
				csiSnapshotForTest(1000, "123/456/789", testVolumeID, true),
			),
		},
		{
			name:    "snapshot id not found returns empty",
			request: &csi.ListSnapshotsRequest{SnapshotId: "123/456/789"},
			setup: func(env controllerTestEnv) {
				env.client.EXPECT().GetNFSSnapshot(gomock.Any(), 123, 456, 789).
					Return(nil, linodeAPIError(http.StatusNotFound))
			},
			wantResponse: emptyListSnapshotsResponse(),
		},
		{
			name:     "invalid snapshot id",
			request:  &csi.ListSnapshotsRequest{SnapshotId: "789"},
			wantCode: codes.InvalidArgument,
		},
		{
			name:    "source volume id listing",
			request: &csi.ListSnapshotsRequest{SourceVolumeId: testVolumeID},
			setup: func(env controllerTestEnv) {
				env.client.EXPECT().ListNFSSnapshots(gomock.Any(), 123, 456, gomock.Eq(pageOptions)).
					Return([]linodego.NFSSnapshot{snapshot789, snapshot790}, nil)
			},
			wantResponse: listSnapshotsResponse(
				csiSnapshotForTest(1000, "123/456/789", testVolumeID, true),
				csiSnapshotForTest(2000, "123/456/790", testVolumeID, false),
			),
		},
		{
			name:    "max entries larger than result returns all entries",
			request: &csi.ListSnapshotsRequest{SourceVolumeId: testVolumeID, MaxEntries: 3},
			setup: func(env controllerTestEnv) {
				env.client.EXPECT().ListNFSSnapshots(gomock.Any(), 123, 456, gomock.Eq(pageOptions)).
					Return([]linodego.NFSSnapshot{snapshot789, snapshot790}, nil)
			},
			wantResponse: listSnapshotsResponse(
				csiSnapshotForTest(1000, "123/456/789", testVolumeID, true),
				csiSnapshotForTest(2000, "123/456/790", testVolumeID, false),
			),
		},
		{
			name:    "source volume id not found returns empty",
			request: &csi.ListSnapshotsRequest{SourceVolumeId: testVolumeID},
			setup: func(env controllerTestEnv) {
				env.client.EXPECT().ListNFSSnapshots(gomock.Any(), 123, 456, gomock.Eq(pageOptions)).
					Return(nil, linodeAPIError(http.StatusNotFound))
			},
			wantResponse: emptyListSnapshotsResponse(),
		},
		{
			name:     "invalid source volume id",
			request:  &csi.ListSnapshotsRequest{SourceVolumeId: "456"},
			wantCode: codes.InvalidArgument,
		},
		{
			name:    "snapshot and source filters match",
			request: &csi.ListSnapshotsRequest{SnapshotId: "123/456/789", SourceVolumeId: testVolumeID},
			setup: func(env controllerTestEnv) {
				env.client.EXPECT().GetNFSSnapshot(gomock.Any(), 123, 456, 789).Return(&snapshot789, nil)
			},
			wantResponse: listSnapshotsResponse(
				csiSnapshotForTest(1000, "123/456/789", testVolumeID, true),
			),
		},
		{
			name:         "snapshot and source filters mismatch",
			request:      &csi.ListSnapshotsRequest{SnapshotId: "123/456/789", SourceVolumeId: "321/654"},
			wantResponse: emptyListSnapshotsResponse(),
		},
		{
			name:     "unfiltered listing is rejected",
			request:  &csi.ListSnapshotsRequest{},
			wantCode: codes.InvalidArgument,
		},
		{
			name:     "negative max entries is rejected",
			request:  &csi.ListSnapshotsRequest{SourceVolumeId: testVolumeID, MaxEntries: -1},
			wantCode: codes.InvalidArgument,
		},
		{
			name:     "malformed starting token is rejected",
			request:  &csi.ListSnapshotsRequest{SourceVolumeId: testVolumeID, StartingToken: "invalid"},
			wantCode: codes.Aborted,
		},
		{
			name:     "negative starting token is rejected",
			request:  &csi.ListSnapshotsRequest{SourceVolumeId: testVolumeID, StartingToken: "-1"},
			wantCode: codes.Aborted,
		},
		{
			name:    "first page returns next token",
			request: &csi.ListSnapshotsRequest{SourceVolumeId: testVolumeID, MaxEntries: 1},
			setup: func(env controllerTestEnv) {
				env.client.EXPECT().ListNFSSnapshots(gomock.Any(), 123, 456, gomock.Eq(pageOptions)).
					Return([]linodego.NFSSnapshot{snapshot789, snapshot790}, nil)
			},
			wantResponse: listSnapshotsResponseWithToken(
				"1",
				csiSnapshotForTest(1000, "123/456/789", testVolumeID, true),
			),
		},
		{
			name:    "starting token with zero max returns all remaining entries",
			request: &csi.ListSnapshotsRequest{SourceVolumeId: testVolumeID, StartingToken: "1"},
			setup: func(env controllerTestEnv) {
				env.client.EXPECT().ListNFSSnapshots(gomock.Any(), 123, 456, gomock.Eq(pageOptions)).
					Return([]linodego.NFSSnapshot{snapshot789, snapshot790}, nil)
			},
			wantResponse: listSnapshotsResponse(
				csiSnapshotForTest(2000, "123/456/790", testVolumeID, false),
			),
		},
		{
			name:    "final limited page omits next token",
			request: &csi.ListSnapshotsRequest{SourceVolumeId: testVolumeID, StartingToken: "1", MaxEntries: 1},
			setup: func(env controllerTestEnv) {
				env.client.EXPECT().ListNFSSnapshots(gomock.Any(), 123, 456, gomock.Eq(pageOptions)).
					Return([]linodego.NFSSnapshot{snapshot789, snapshot790}, nil)
			},
			wantResponse: listSnapshotsResponse(
				csiSnapshotForTest(2000, "123/456/790", testVolumeID, false),
			),
		},
		{
			name:    "out of range starting token is rejected",
			request: &csi.ListSnapshotsRequest{SourceVolumeId: testVolumeID, StartingToken: "2"},
			setup: func(env controllerTestEnv) {
				env.client.EXPECT().ListNFSSnapshots(gomock.Any(), 123, 456, gomock.Eq(pageOptions)).
					Return([]linodego.NFSSnapshot{snapshot789, snapshot790}, nil)
			},
			wantCode: codes.Aborted,
		},
		{
			name:    "missing creation timestamp is rejected",
			request: &csi.ListSnapshotsRequest{SourceVolumeId: testVolumeID},
			setup: func(env controllerTestEnv) {
				snapshot := snapshot789
				snapshot.Created = nil
				env.client.EXPECT().ListNFSSnapshots(gomock.Any(), 123, 456, gomock.Eq(pageOptions)).
					Return([]linodego.NFSSnapshot{snapshot}, nil)
			},
			wantCode: codes.Internal,
		},
		{
			name:    "get backend error maps to grpc code",
			request: &csi.ListSnapshotsRequest{SnapshotId: "123/456/789"},
			setup: func(env controllerTestEnv) {
				env.client.EXPECT().GetNFSSnapshot(gomock.Any(), 123, 456, 789).
					Return(nil, linodeAPIError(http.StatusServiceUnavailable))
			},
			wantCode: codes.Unavailable,
		},
		{
			name:    "list backend error maps to grpc code",
			request: &csi.ListSnapshotsRequest{SourceVolumeId: testVolumeID},
			setup: func(env controllerTestEnv) {
				env.client.EXPECT().ListNFSSnapshots(gomock.Any(), 123, 456, gomock.Eq(pageOptions)).
					Return(nil, linodeAPIError(http.StatusServiceUnavailable))
			},
			wantCode: codes.Unavailable,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			env := newControllerTestEnv(t)
			if tt.setup != nil {
				tt.setup(env)
			}

			response, err := env.server.ListSnapshots(context.Background(), tt.request)
			if status.Code(err) != tt.wantCode {
				t.Fatalf("ListSnapshots() code = %v, want %v (err = %v)", status.Code(err), tt.wantCode, err)
			}
			if tt.wantCode != codes.OK {
				return
			}
			if !proto.Equal(response, tt.wantResponse) {
				t.Fatalf("ListSnapshots() response = %#v, want %#v", response, tt.wantResponse)
			}
		})
	}
}
*/

func TestControllerServerUnimplementedRPCs(t *testing.T) {
	tests := []struct {
		name string
		call func(*ControllerServer) error
	}{
		{name: "GetCapacity", call: func(server *ControllerServer) error {
			_, err := server.GetCapacity(context.Background(), &csi.GetCapacityRequest{})
			return err
		}},
		{name: "ListVolumes", call: func(server *ControllerServer) error {
			_, err := server.ListVolumes(context.Background(), &csi.ListVolumesRequest{})
			return err
		}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := &ControllerServer{driver: &LinodeDriver{}}

			err := tt.call(server)
			if status.Code(err) != codes.Unimplemented {
				t.Fatalf("%s code = %v, want %v", tt.name, status.Code(err), codes.Unimplemented)
			}
		})
	}
}

func mountCapability(mode csi.VolumeCapability_AccessMode_Mode) *csi.VolumeCapability {
	return &csi.VolumeCapability{
		AccessType: &csi.VolumeCapability_Mount{Mount: &csi.VolumeCapability_MountVolume{}},
		AccessMode: &csi.VolumeCapability_AccessMode{Mode: mode},
	}
}

// TODO: Restore snapshot test helpers when the NFS snapshot API is available.
/*
func listSnapshotsResponse(snapshots ...*csi.Snapshot) *csi.ListSnapshotsResponse {
	return listSnapshotsResponseWithToken("", snapshots...)
}

func listSnapshotsResponseWithToken(nextToken string, snapshots ...*csi.Snapshot) *csi.ListSnapshotsResponse {
	entries := make([]*csi.ListSnapshotsResponse_Entry, 0, len(snapshots))
	for _, snapshot := range snapshots {
		entries = append(entries, &csi.ListSnapshotsResponse_Entry{Snapshot: snapshot})
	}
	return &csi.ListSnapshotsResponse{Entries: entries, NextToken: nextToken}
}

func emptyListSnapshotsResponse() *csi.ListSnapshotsResponse {
	return &csi.ListSnapshotsResponse{Entries: []*csi.ListSnapshotsResponse_Entry{}}
}

func csiSnapshotForTest(sizeBytes int64, snapshotID, sourceVolumeID string, ready bool) *csi.Snapshot {
	return &csi.Snapshot{
		SizeBytes:      sizeBytes,
		SnapshotId:     snapshotID,
		SourceVolumeId: sourceVolumeID,
		CreationTime:   timestamppb.New(*timestamp),
		ReadyToUse:     ready,
	}
}
*/

func linodeAPIError(code int) error {
	return &linodego.Error{Code: code, Message: http.StatusText(code)}
}
