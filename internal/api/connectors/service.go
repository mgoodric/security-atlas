// Package connectors implements the ConnectorRegistryService gRPC service.
// The handler reads the caller's tenant from the auth context (slice 003)
// and never accepts a client-supplied tenant_id.
//
// There is no HTTP connector route to share a rule with. Register follows
// the rule for pushing evidence (POST /v1/evidence:push), since a connector
// registers with the key it pushes with: admin, grc_engineer or
// control_owner. List is a program-wide read: admin or grc_engineer.
package connectors

import (
	"context"
	"errors"
	"log/slog"
	"slices"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	connectorsv1 "github.com/mgoodric/security-atlas/gen/proto/connectors/v1"
	"github.com/mgoodric/security-atlas/internal/api/authctx"
	"github.com/mgoodric/security-atlas/internal/api/connectorregistry"
	"github.com/mgoodric/security-atlas/internal/api/credstore"
	"github.com/mgoodric/security-atlas/internal/authz"
)

type Service struct {
	connectorsv1.UnimplementedConnectorRegistryServiceServer
	store connectorregistry.Store
	// roles is called per request: the database pool is attached after
	// the service is built.
	roles func() authz.RolesResolver
}

// New constructs the handler. roles looks up a user's live tenant roles.
func New(store connectorregistry.Store, roles func() authz.RolesResolver) *Service {
	return &Service{store: store, roles: roles}
}

var (
	registerRoles = []authz.Role{authz.RoleAdmin, authz.RoleGRCEngineer, authz.RoleControlOwner}
	listRoles     = []authz.Role{authz.RoleAdmin, authz.RoleGRCEngineer}
)

// authorize returns the caller's credential if it holds one of allowed.
func (s *Service) authorize(ctx context.Context, allowed []authz.Role) (credstore.Credential, error) {
	cred, ok := authctx.CredentialFromContext(ctx)
	if !ok {
		return cred, status.Error(codes.Unauthenticated, "no credential in context")
	}
	held, err := authz.EffectiveRoles(ctx, s.roles(), cred)
	if err != nil {
		slog.ErrorContext(ctx, "connector registry: role lookup failed", "error", err)
		return cred, status.Error(codes.Unavailable, "authorize: role lookup failed")
	}
	for _, r := range held {
		if slices.Contains(allowed, r) {
			return cred, nil
		}
	}
	return cred, status.Error(codes.PermissionDenied, "this credential's roles do not allow this call")
}

func (s *Service) Register(ctx context.Context, req *connectorsv1.RegisterRequest) (*connectorsv1.RegisterResponse, error) {
	cred, err := s.authorize(ctx, registerRoles)
	if err != nil {
		return nil, err
	}
	switch {
	case req.GetName() == "":
		return nil, status.Error(codes.InvalidArgument, "name is required")
	case req.GetVersion() == "":
		return nil, status.Error(codes.InvalidArgument, "version is required")
	case req.GetInstanceId() == "":
		return nil, status.Error(codes.InvalidArgument, "instance_id is required")
	case len(req.GetSupportedKinds()) == 0:
		return nil, status.Error(codes.InvalidArgument, "supported_kinds is required")
	case len(req.GetProfilesSupported()) == 0:
		return nil, status.Error(codes.InvalidArgument, "profiles_supported is required")
	}

	handle, err := s.store.Register(cred.TenantID, req.GetName(), req.GetVersion(), req.GetInstanceId(), req.GetSupportedKinds(), req.GetProfilesSupported())
	if err != nil {
		if errors.Is(err, connectorregistry.ErrAlreadyRegistered) {
			return nil, status.Error(codes.AlreadyExists, "connector instance already registered")
		}
		return nil, status.Errorf(codes.Internal, "register: %v", err)
	}
	return &connectorsv1.RegisterResponse{Handle: handleToProto(handle)}, nil
}

func (s *Service) List(ctx context.Context, _ *connectorsv1.ListRequest) (*connectorsv1.ListResponse, error) {
	cred, err := s.authorize(ctx, listRoles)
	if err != nil {
		return nil, err
	}
	handles := s.store.List(cred.TenantID)
	out := make([]*connectorsv1.ConnectorHandle, 0, len(handles))
	for _, h := range handles {
		out = append(out, handleToProto(h))
	}
	return &connectorsv1.ListResponse{Handles: out}, nil
}

func handleToProto(h connectorregistry.Handle) *connectorsv1.ConnectorHandle {
	return &connectorsv1.ConnectorHandle{
		Id:                h.ID,
		TenantId:          h.TenantID,
		Name:              h.Name,
		Version:           h.Version,
		InstanceId:        h.InstanceID,
		SupportedKinds:    h.SupportedKinds,
		ProfilesSupported: h.ProfilesSupported,
		RegisteredAt:      timestamppb.New(h.RegisteredAt),
	}
}
