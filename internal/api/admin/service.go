// Package admin implements the AdminCredentialsService gRPC service. It
// translates RPCs into credstore operations and shapes the proto responses.
package admin

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	adminv1 "github.com/mgoodric/security-atlas/gen/proto/admin/v1"
	"github.com/mgoodric/security-atlas/internal/api/admincreds"
	"github.com/mgoodric/security-atlas/internal/api/authctx"
	"github.com/mgoodric/security-atlas/internal/api/credstore"
	"github.com/mgoodric/security-atlas/internal/auth/apikeystore"
	"github.com/mgoodric/security-atlas/internal/scope"
	"github.com/mgoodric/security-atlas/internal/tenancy"
)

// Service implements adminv1.AdminCredentialsServiceServer.
type Service struct {
	adminv1.UnimplementedAdminCredentialsServiceServer
	store    *credstore.Store
	keys     *apikeystore.Store
	resetter BootstrapResetter
}

// keyStoreTimeout bounds each api_keys call an RPC makes.
const keyStoreTimeout = 5 * time.Second

// SetAPIKeyStore makes api_keys the record List, Rotate and Revoke read, so
// they see keys issued, rotated or revoked through the HTTP admin API
// without a restart (#3245). Memory-only keys stay with the credstore. Call
// it before serving.
func (s *Service) SetAPIKeyStore(keys *apikeystore.Store) {
	s.keys = keys
}

// BootstrapResetter performs the first-login recovery reset for the
// ResetBootstrap RPC (#2121). The api.Server implements it with the same
// code the HTTP reset-bootstrap endpoint runs; it lives behind an
// interface because that code needs the platform status and the
// bootstrap-token path, which this package does not hold.
type BootstrapResetter interface {
	ResetBootstrap(ctx context.Context, req *adminv1.ResetBootstrapRequest) (*adminv1.ResetBootstrapResponse, error)
}

// New constructs the service.
func New(store *credstore.Store) *Service {
	return &Service{store: store}
}

// SetBootstrapResetter wires the ResetBootstrap RPC. Without it the RPC
// returns Unavailable.
func (s *Service) SetBootstrapResetter(r BootstrapResetter) {
	s.resetter = r
}

// ResetBootstrap re-arms first login for an operator locked out of it
// (#2121). The resetter authorizes the caller: RequireAdmin, then the
// install must have exactly one tenant.
func (s *Service) ResetBootstrap(ctx context.Context, req *adminv1.ResetBootstrapRequest) (*adminv1.ResetBootstrapResponse, error) {
	if s.resetter == nil {
		return nil, status.Error(codes.Unavailable, "bootstrap reset not configured")
	}
	return s.resetter.ResetBootstrap(ctx, req)
}

// Issue creates a new API key and returns the bearer token exactly once.
// A user caller is recorded as the key's minter, for attribution only
// (#1947): the key outlives that user's access.
func (s *Service) Issue(ctx context.Context, req *adminv1.IssueRequest) (*adminv1.IssueResponse, error) {
	caller, err := RequireAdmin(ctx)
	if err != nil {
		return nil, err
	}
	tenant, err := requestTenant(caller, req.GetTenantId())
	if err != nil {
		return nil, err
	}
	// A nil ttl is 0, "no expiry". A negative one is refused, matching the
	// HTTP path's ttl_seconds >= 0 (#1906). AsDuration saturates rather
	// than wrapping, so no upper bound is needed here (#1914 D3).
	ttl := req.GetTtl().AsDuration()
	if ttl < 0 {
		return nil, status.Error(codes.InvalidArgument, "ttl must not be negative")
	}
	// The predicate is persisted as JSONB and enforced at push (#2435);
	// a legacy key=value form is converted, a malformed one refused.
	predicate, err := scope.NormalizeCredentialPredicate(req.GetScopePredicate())
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	// The same mint guard as POST /v1/admin/credentials (#3162). RequireAdmin
	// admits only IsAdmin callers, for whom the guard always passes today; it
	// is kept so that a gate widened to tenant admins stays guarded. is_admin
	// and is_approver are not in this request, so they are false.
	if msg := admincreds.MintWithinCaller(caller, false, false, req.GetOwnerRoles()); msg != "" {
		return nil, status.Error(codes.PermissionDenied, msg)
	}
	cred, bearer, err := s.store.IssueMintedAudited(ctx, caller, tenant, predicate, req.GetKinds(), ttl, req.GetOwnerRoles())
	if err != nil {
		return nil, status.Errorf(codes.Internal, "issue: %v", err)
	}
	return &adminv1.IssueResponse{
		Handle:      handleFromCred(cred),
		BearerToken: bearer,
	}, nil
}

// Rotate issues a successor token and starts the predecessor's grace window.
// Some keys with an api_keys row are refused; see mayRotate.
func (s *Service) Rotate(ctx context.Context, req *adminv1.RotateRequest) (*adminv1.RotateResponse, error) {
	caller, err := requireKeyID(ctx, req.GetId())
	if err != nil {
		return nil, err
	}
	var (
		successor            credstore.Credential
		bearer               string
		predecessorExpiresAt time.Time
	)
	if s.inDatabase(req.GetId()) {
		err = s.withKey(ctx, caller, req.GetId(), func(kctx context.Context, id uuid.UUID) (kerr error) {
			successor, bearer, predecessorExpiresAt, kerr = s.keys.RotateWithGrace(
				kctx, caller.TenantID, id, apikeystore.ActorOf(caller), s.store.RotationGrace(), mayRotate(caller))
			return kerr
		})
	} else if err = s.requireOwnKey(caller, req.GetId()); err != nil {
		return nil, err
	} else {
		successor, bearer, predecessorExpiresAt, err = s.store.RotateAudited(ctx, caller, req.GetId())
	}
	if err != nil {
		if _, refused := status.FromError(err); refused {
			return nil, err
		}
		if unknownKey(err) {
			return nil, status.Errorf(codes.NotFound, "unknown key id %q", req.GetId())
		}
		if errors.Is(err, credstore.ErrPersonalKeyNotRotatable) {
			return nil, status.Error(codes.FailedPrecondition, "a personal API key cannot be rotated; revoke it and create another")
		}
		return nil, status.Errorf(codes.Internal, "rotate: %v", err)
	}
	return &adminv1.RotateResponse{
		Handle:               handleFromCred(successor),
		BearerToken:          bearer,
		PredecessorExpiresAt: timestamppb.New(predecessorExpiresAt),
	}, nil
}

// Revoke invalidates the key immediately.
func (s *Service) Revoke(ctx context.Context, req *adminv1.RevokeRequest) (*adminv1.RevokeResponse, error) {
	caller, err := requireKeyID(ctx, req.GetId())
	if err != nil {
		return nil, err
	}
	if s.inDatabase(req.GetId()) {
		err = s.withKey(ctx, caller, req.GetId(), func(kctx context.Context, id uuid.UUID) error {
			return s.keys.Revoke(kctx, caller.TenantID, id, apikeystore.ActorOf(caller))
		})
		if err == nil {
			s.store.MarkRevokedInMemory(req.GetId())
		}
	} else if err = s.requireOwnKey(caller, req.GetId()); err != nil {
		return nil, err
	} else {
		err = s.store.RevokeAudited(ctx, caller, req.GetId())
	}
	if err != nil {
		if unknownKey(err) {
			return nil, status.Errorf(codes.NotFound, "unknown key id %q", req.GetId())
		}
		return nil, status.Errorf(codes.Internal, "revoke: %v", err)
	}
	return &adminv1.RevokeResponse{}, nil
}

// List enumerates active credentials for a tenant. No tokens returned.
func (s *Service) List(ctx context.Context, req *adminv1.ListRequest) (*adminv1.ListResponse, error) {
	caller, err := RequireAdmin(ctx)
	if err != nil {
		return nil, err
	}
	tenant, err := requestTenant(caller, req.GetTenantId())
	if err != nil {
		return nil, err
	}
	creds, err := s.listKeys(ctx, tenant)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "list: %v", err)
	}
	handles := make([]*adminv1.ApiKeyHandle, 0, len(creds))
	for _, c := range creds {
		handles = append(handles, handleFromCred(c))
	}
	return &adminv1.ListResponse{Handles: handles}, nil
}

// RequireAdmin is the gate every AdminCredentialsService RPC passes
// first, the gRPC twin of the HTTP admincreds requireAdmin (#2167): the
// caller must hold an admin credential. A missing credential is
// Unauthenticated, a non-admin one PermissionDenied. It returns the
// caller so the RPC can scope its work to the caller's tenant.
func RequireAdmin(ctx context.Context) (credstore.Credential, error) {
	caller, ok := authctx.CredentialFromContext(ctx)
	if !ok {
		return credstore.Credential{}, status.Error(codes.Unauthenticated, "missing credential")
	}
	if !caller.IsAdmin {
		return credstore.Credential{}, status.Error(codes.PermissionDenied, "admin credential required")
	}
	return caller, nil
}

// requireKeyID gates Rotate and Revoke: an admin caller naming a key.
func requireKeyID(ctx context.Context, id string) (credstore.Credential, error) {
	caller, err := RequireAdmin(ctx)
	if err != nil {
		return credstore.Credential{}, err
	}
	if id == "" {
		return credstore.Credential{}, status.Error(codes.InvalidArgument, "id is required")
	}
	return caller, nil
}

// requireOwnKey keeps a credstore Rotate or Revoke inside the caller's
// tenant. A key in another tenant is NotFound, as on the HTTP path, so a
// caller learns nothing about other tenants' ids.
func (s *Service) requireOwnKey(caller credstore.Credential, id string) error {
	if tenant, ok := s.store.TenantOf(id); !ok || tenant != caller.TenantID {
		return status.Errorf(codes.NotFound, "unknown key id %q", id)
	}
	return nil
}

// mayRotate refuses a rotation whose successor the caller must not get. A
// rotate returns the new plaintext, so another user's key is refused: holding
// it would be acting as that user. A calendar feed token is refused because
// the feed reads only the credstore's memory, which a successor written to
// api_keys does not reach. Both can still be revoked.
func mayRotate(caller credstore.Credential) func(credstore.Credential) error {
	return func(key credstore.Credential) error {
		if credstore.OwnedByUser(key) {
			owner, _ := credstore.CallerUserID(key)
			if self, isUser := credstore.CallerUserID(caller); !isUser || self != owner {
				return status.Error(codes.PermissionDenied, "this key belongs to another user and cannot be rotated; revoke it instead")
			}
		}
		if slices.Contains(key.Kinds, credstore.KindCalendarRead) {
			return status.Error(codes.FailedPrecondition, "a calendar feed token cannot be rotated; revoke it and subscribe to the calendar again")
		}
		return nil
	}
}

// inDatabase reports whether id is to be acted on in api_keys.
func (s *Service) inDatabase(id string) bool {
	return s.keys != nil && !s.store.MemoryOnly(id)
}

// withKey runs fn for the api_keys row id names, under the caller's tenant
// context, which is what keeps it inside that tenant. An id or tenant that
// cannot name a row is ErrUnknownKey.
func (s *Service) withKey(ctx context.Context, caller credstore.Credential, id string, fn func(context.Context, uuid.UUID) error) error {
	raw, ok := strings.CutPrefix(id, "key_")
	if !ok {
		return apikeystore.ErrUnknownKey
	}
	keyID, err := uuid.Parse(raw)
	if err != nil {
		return apikeystore.ErrUnknownKey
	}
	tctx, err := tenancy.WithTenant(ctx, caller.TenantID)
	if err != nil {
		return apikeystore.ErrUnknownKey
	}
	tctx, cancel := context.WithTimeout(tctx, keyStoreTimeout)
	defer cancel()
	return fn(tctx, keyID)
}

func unknownKey(err error) bool {
	return errors.Is(err, credstore.ErrUnknownKey) || errors.Is(err, apikeystore.ErrUnknownKey)
}

// listKeys is the tenant's live keys: the api_keys rows, plus the memory-only
// credstore keys that have none.
func (s *Service) listKeys(ctx context.Context, tenant string) ([]credstore.Credential, error) {
	mem := s.store.List(tenant)
	if s.keys == nil {
		return mem, nil
	}
	tctx, err := tenancy.WithTenant(ctx, tenant)
	if err != nil {
		return nil, err
	}
	tctx, cancel := context.WithTimeout(tctx, keyStoreTimeout)
	defer cancel()
	rows, err := s.keys.List(tctx, tenant)
	if err != nil {
		return nil, err
	}
	// The credstore's last-use time is in memory only, so it can be newer.
	lastUsed := make(map[string]time.Time, len(mem))
	for _, c := range mem {
		lastUsed[c.ID] = c.LastUsedAt
	}
	now := time.Now().UTC()
	out := make([]credstore.Credential, 0, len(rows)+len(mem))
	for _, c := range rows {
		// The row list drops only revoked keys.
		if !c.RetiresAt.IsZero() && now.After(c.RetiresAt) {
			continue
		}
		if exp := c.ExpiresAt(); !exp.IsZero() && now.After(exp) {
			continue
		}
		if t := lastUsed[c.ID]; t.After(c.LastUsedAt) {
			c.LastUsedAt = t
		}
		out = append(out, c)
	}
	for _, c := range mem {
		if s.store.MemoryOnly(c.ID) {
			out = append(out, c)
		}
	}
	return out, nil
}

// requestTenant is the tenant an Issue or List acts in: the caller's own
// credential tenant (#1762). Admin credentials are tenant-scoped, so a
// tenant_id naming any other tenant is refused (#2167); naming the
// caller's own is accepted for older clients. A caller with no tenant
// (empty, or the all-zeros id) cannot act in any.
func requestTenant(caller credstore.Credential, requested string) (string, error) {
	own := caller.TenantID
	if own == "" || own == uuid.Nil.String() {
		if requested == "" {
			return "", status.Error(codes.InvalidArgument, "tenant_id is required")
		}
		return "", status.Error(codes.PermissionDenied, "credential is not scoped to a tenant")
	}
	if requested != "" && requested != own {
		return "", status.Error(codes.PermissionDenied, "tenant_id must be the calling credential's tenant")
	}
	return own, nil
}

func handleFromCred(c credstore.Credential) *adminv1.ApiKeyHandle {
	h := &adminv1.ApiKeyHandle{
		Id:             c.ID,
		TenantId:       c.TenantID,
		ScopePredicate: c.ScopePredicate,
		Kinds:          c.Kinds,
		Ttl:            durationpb.New(c.TTL),
		IssuedAt:       timestamppb.New(c.IssuedAt),
		RotatedFrom:    c.RotatedFrom,
		Last_4:         c.Last4,
	}
	if !c.LastUsedAt.IsZero() {
		h.LastUsedAt = timestamppb.New(c.LastUsedAt)
	}
	return h
}
