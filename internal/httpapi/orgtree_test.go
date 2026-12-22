package httpapi

import (
	"context"
	"errors"
	"net"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"indyzai/payroll/internal/platform/authsvc"
	"indyzai/payroll/internal/workspace"
)

type fakeOrgTree struct {
	authsvc.UnimplementedOrgTreeServiceServer
}

func (fakeOrgTree) GetOrgTree(ctx context.Context, in *authsvc.GetOrgTreeRequest) (*authsvc.GetOrgTreeResponse, error) {
	md, _ := metadata.FromIncomingContext(ctx)
	if got := md.Get("authorization"); len(got) != 1 || got[0] != "Bearer good" {
		return nil, status.Error(codes.Unauthenticated, "no")
	}
	if in.TenantId != "tenant-a" {
		return nil, status.Error(codes.PermissionDenied, "no")
	}
	parent, code := "root", "IN"
	return &authsvc.GetOrgTreeResponse{Nodes: []*authsvc.OrgNode{
		{Id: "root", Name: "Company"},
		{Id: "unit", ParentId: &parent, Name: "India", Code: &code, MyRole: "manager"},
	}}, nil
}

func TestDirectoryReadsTheTreeOverGRPC(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := grpc.NewServer()
	authsvc.RegisterOrgTreeServiceServer(server, fakeOrgTree{})
	go server.Serve(listener) //nolint:errcheck // ends with Stop
	defer server.Stop()
	directory, err := NewDirectory(listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	nodes, err := directory.Tree(ctx, "good", "tenant-a")
	want := workspace.Node{ID: "unit", ParentID: "root", Name: "India", Code: "IN", MyRole: "manager"}
	if err != nil || len(nodes) != 2 || nodes[1] != want {
		t.Fatalf("%+v %v", nodes, err)
	}
	if _, err := directory.Tree(ctx, "bad", "tenant-a"); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("bad token: %v", err)
	}
	if _, err := directory.Tree(ctx, "good", "tenant-b"); err == nil {
		t.Fatal("another organization was read")
	}
}
