package api

import (
	"context"
	"errors"
	"net"
	"os"
	"slices"
	"testing"

	"git.julianfamily.org/keepassgo/internal/apitokens"
	"git.julianfamily.org/keepassgo/internal/grpcaddr"
	"git.julianfamily.org/keepassgo/internal/passwords"
	"git.julianfamily.org/keepassgo/internal/session"
	"git.julianfamily.org/keepassgo/internal/vault"
	keepassgov1 "git.julianfamily.org/keepassgo/proto/keepassgo/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	reflectionv1 "google.golang.org/grpc/reflection/grpc_reflection_v1"
)

func TestStartHostServesVaultLifecycleAndSyncsSessionState(t *testing.T) {
	t.Parallel()

	lifecycle := &session.Manager{}
	if err := lifecycle.Create(vault.Model{
		Entries: []vault.Entry{
			testAPITokenEntry(t,
				apitokens.PolicyRule{
					Effect:    apitokens.EffectAllow,
					Operation: apitokens.OperationManageVault,
					Resource: apitokens.Resource{
						Kind: apitokens.ResourceGroup,
						Path: []string{"Root"},
					},
				},
			),
			{ID: "entry-1", Title: "Vault Console", Path: []string{"Root", "Internet"}},
		},
	}, vault.MasterKey{Password: "correct horse battery staple"}); err != nil {
		t.Fatalf("Create() error = %v", err)
	}

	host, err := StartHost("127.0.0.1:0", lifecycle, passwords.DefaultProfiles(), nil, func() bool { return true })
	if err != nil {
		t.Fatalf("StartHost() error = %v", err)
	}
	defer func() { _ = host.Stop() }()

	conn := dialHost(t, host.Address())

	client := keepassgov1.NewVaultServiceClient(conn)
	statusResp, err := client.GetSessionStatus(tokenContext(defaultTestTokenSecret), &keepassgov1.GetSessionStatusRequest{})
	if err != nil {
		t.Fatalf("GetSessionStatus() error = %v", err)
	}
	if statusResp.Locked {
		t.Fatal("GetSessionStatus().Locked = true, want false")
	}
	if !statusResp.Dirty {
		t.Fatal("GetSessionStatus().Dirty = false, want true from dirty provider")
	}

	if err := lifecycle.Lock(); err != nil {
		t.Fatalf("Lock() error = %v", err)
	}
	if err := host.SyncFromLifecycle(); err != nil {
		t.Fatalf("SyncFromLifecycle() after lock error = %v", err)
	}

	statusResp, err = client.GetSessionStatus(tokenContext(defaultTestTokenSecret), &keepassgov1.GetSessionStatusRequest{})
	if err != nil {
		t.Fatalf("GetSessionStatus() after lock error = %v", err)
	}
	if !statusResp.Locked {
		t.Fatal("GetSessionStatus().Locked = false, want true after lifecycle lock")
	}
}

func TestStartHostServesOverUnixSocket(t *testing.T) {
	t.Parallel()

	socketDir := t.TempDir()
	socketPath := socketDir + "/keepassgo.sock"
	lifecycle := &session.Manager{}
	if err := lifecycle.Create(vault.Model{
		Entries: []vault.Entry{
			testAPITokenEntry(t,
				apitokens.PolicyRule{Effect: apitokens.EffectAllow, Operation: apitokens.OperationManageVault, Resource: apitokens.Resource{Kind: apitokens.ResourceGroup, Path: []string{"Root"}}},
			),
		},
	}, vault.MasterKey{Password: "correct horse battery staple"}); err != nil {
		t.Fatalf("Create() error = %v", err)
	}

	host, err := StartHost("unix://"+socketPath, lifecycle, passwords.DefaultProfiles(), nil, func() bool { return false })
	if err != nil {
		t.Fatalf("StartHost() error = %v", err)
	}
	if got := host.Address(); got != "unix://"+socketPath {
		t.Fatalf("host.Address() = %q, want %q", got, "unix://"+socketPath)
	}
	if _, err := os.Stat(socketPath); err != nil {
		t.Fatalf("Stat(socketPath) error = %v", err)
	}

	conn := dialHost(t, host.Address())
	reflectionClient := reflectionv1.NewServerReflectionClient(conn)
	stream, err := reflectionClient.ServerReflectionInfo(context.Background())
	if err != nil {
		t.Fatalf("ServerReflectionInfo() error = %v", err)
	}
	t.Cleanup(func() {
		if err := stream.CloseSend(); err != nil {
			t.Errorf("ServerReflectionInfo().CloseSend() error = %v", err)
		}
	})
	if err := stream.Send(&reflectionv1.ServerReflectionRequest{
		MessageRequest: &reflectionv1.ServerReflectionRequest_ListServices{ListServices: ""},
	}); err != nil {
		t.Fatalf("ServerReflectionInfo().Send(ListServices) error = %v", err)
	}
	response, err := stream.Recv()
	if err != nil {
		t.Fatalf("ServerReflectionInfo().Recv(ListServices) error = %v", err)
	}
	var services []string
	for _, service := range response.GetListServicesResponse().GetService() {
		services = append(services, service.GetName())
	}
	wantService := keepassgov1.VaultService_ServiceDesc.ServiceName
	if !slices.Contains(services, wantService) {
		t.Errorf("ServerReflectionInfo().ListServices() = %v, want service %q", services, wantService)
	}
	if err := stream.Send(&reflectionv1.ServerReflectionRequest{
		MessageRequest: &reflectionv1.ServerReflectionRequest_FileContainingSymbol{FileContainingSymbol: wantService},
	}); err != nil {
		t.Fatalf("ServerReflectionInfo().Send(FileContainingSymbol(%q)) error = %v", wantService, err)
	}
	response, err = stream.Recv()
	if err != nil {
		t.Fatalf("ServerReflectionInfo().Recv(FileContainingSymbol(%q)) error = %v", wantService, err)
	}
	if got := len(response.GetFileDescriptorResponse().GetFileDescriptorProto()); got == 0 {
		t.Errorf("ServerReflectionInfo().FileContainingSymbol(%q) descriptor count = %d, want > 0", wantService, got)
	}

	if err := host.Stop(); err != nil {
		t.Fatalf("Stop() error = %v", err)
	}
	if _, err := os.Stat(socketPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("socket exists after Stop(), err = %v, want not-exist", err)
	}
}

func dialHost(t *testing.T, addr string) *grpc.ClientConn {
	t.Helper()

	network, endpoint, err := grpcaddr.Parse(addr)
	if err != nil {
		t.Fatalf("Parse(%q) error = %v", addr, err)
	}
	conn, err := grpc.NewClient("passthrough:///"+addr,
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) {
			return net.Dial(network, endpoint)
		}),
	)
	if err != nil {
		t.Fatalf("grpc.NewClient(%q) error = %v", addr, err)
	}
	t.Cleanup(func() {
		if err := conn.Close(); err != nil {
			t.Errorf("ClientConn.Close(%q) error = %v", addr, err)
		}
	})
	return conn
}
