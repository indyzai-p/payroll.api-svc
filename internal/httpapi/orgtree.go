package httpapi

import (
	"context"
	"fmt"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"indyzai/payroll/internal/platform/authsvc"
	"indyzai/payroll/internal/workspace"
)

// Directory reads a tenant's organization tree as the signed-in user.
type Directory interface {
	Tree(ctx context.Context, token, tenant string) ([]workspace.Node, error)
}

type grpcDirectory struct{ client authsvc.OrgTreeServiceClient }

// NewDirectory reads organization trees with the auth service's gRPC GetOrgTree and the user's own
// token, so auth decides whether they may see the organization and which role they hold on each unit.
func NewDirectory(addr string) (Directory, error) {
	conn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return nil, err
	}
	return &grpcDirectory{authsvc.NewOrgTreeServiceClient(conn)}, nil
}

func (d *grpcDirectory) Tree(ctx context.Context, token, tenant string) ([]workspace.Node, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	ctx = metadata.AppendToOutgoingContext(ctx, "authorization", "Bearer "+token)
	res, err := d.client.GetOrgTree(ctx, &authsvc.GetOrgTreeRequest{TenantId: tenant})
	if status.Code(err) == codes.Unauthenticated {
		return nil, ErrUnauthenticated
	}
	if err != nil {
		return nil, fmt.Errorf("organization tree: %w", err)
	}
	out := make([]workspace.Node, 0, len(res.Nodes))
	for _, n := range res.Nodes {
		out = append(out, workspace.Node{ID: n.Id, ParentID: n.GetParentId(), Name: n.Name, Code: n.GetCode(), MyRole: n.MyRole})
	}
	return out, nil
}
