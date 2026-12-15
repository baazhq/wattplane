package inventorymanager_test

import (
	"bytes"
	"context"
	"encoding/hex"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
	"github.com/baazhq/wattplane/internal/sitetoken"
)

var _tokenKey = []byte("the console's key, at least thirty-two bytes")

func registration() *inventoryv1.RegisterNodeRequest {
	return &inventoryv1.RegisterNodeRequest{
		Node: &inventoryv1.NodeInfo{Cluster: "c", Name: "n1", AgentVersion: "test", BasePowerMw: 200_000},
		Gpus: []*inventoryv1.GpuInfo{gpuInfo("GPU-1", 0)},
	}
}

func TestEnsureSiteTokenKeepsTheFirst(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()

	first := sitetoken.Make(_tokenKey, "nonce-1")
	got, err := h.sites.EnsureSiteToken(ctx, &inventoryv1.EnsureSiteTokenRequest{Nonce: "nonce-1", TokenHash: sitetoken.Hash(first)})
	if err != nil {
		t.Fatal(err)
	}
	if !got.GetCreated() || got.GetToken().GetNonce() != "nonce-1" || !bytes.Equal(got.GetToken().GetTokenHash(), sitetoken.Hash(first)) ||
		!got.GetToken().GetCreatedAt().AsTime().Equal(_t0) {
		t.Fatalf("first EnsureSiteToken = %v", got)
	}
	// A second token does not take the first one's place.
	second := sitetoken.Make(_tokenKey, "nonce-2")
	got, err = h.sites.EnsureSiteToken(ctx, &inventoryv1.EnsureSiteTokenRequest{Nonce: "nonce-2", TokenHash: sitetoken.Hash(second)})
	if err != nil {
		t.Fatal(err)
	}
	if got.GetCreated() || got.GetToken().GetNonce() != "nonce-1" {
		t.Fatalf("second EnsureSiteToken = %v, want the first token kept", got)
	}

	for name, req := range map[string]*inventoryv1.EnsureSiteTokenRequest{
		"no nonce":   {TokenHash: sitetoken.Hash(first)},
		"long nonce": {Nonce: string(bytes.Repeat([]byte("n"), 65)), TokenHash: sitetoken.Hash(first)},
		"short hash": {Nonce: "n", TokenHash: []byte("abc")},
	} {
		if _, err := h.sites.EnsureSiteToken(ctx, req); status.Code(err) != codes.InvalidArgument {
			t.Errorf("%s: err = %v, want INVALID_ARGUMENT", name, err)
		}
	}
}

func TestAgentCallsNeedTheSiteToken(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	token := sitetoken.Make(_tokenKey, "nonce-1")
	if _, err := h.sites.EnsureSiteToken(ctx, &inventoryv1.EnsureSiteTokenRequest{Nonce: "nonce-1", TokenHash: sitetoken.Hash(token)}); err != nil {
		t.Fatal(err)
	}

	agentWith := func(opts ...grpc.DialOption) inventoryv1.AgentServiceClient {
		return inventoryv1.NewAgentServiceClient(h.dial(t, opts...))
	}
	for name, tt := range map[string]struct {
		client inventoryv1.AgentServiceClient
		want   codes.Code
	}{
		"no token":         {agentWith(), codes.Unauthenticated},
		"another token":    {agentWith(grpc.WithPerRPCCredentials(sitetoken.Credentials(sitetoken.Make(_tokenKey, "nonce-2")))), codes.Unauthenticated},
		"the site's token": {agentWith(grpc.WithPerRPCCredentials(sitetoken.Credentials(token))), codes.OK},
		"the agent token":  {h.agent, codes.OK},
		"the token's hash": {agentWith(grpc.WithPerRPCCredentials(sitetoken.Credentials(hex.EncodeToString(sitetoken.Hash(token))))), codes.Unauthenticated},
	} {
		_, err := tt.client.RegisterNode(ctx, registration())
		if status.Code(err) != tt.want {
			t.Errorf("%s: RegisterNode err = %v, want %v", name, err, tt.want)
		}
		_, err = tt.client.ReportSamples(ctx, &inventoryv1.ReportSamplesRequest{Cluster: "c", NodeName: "n1", SampledAt: nil})
		if tt.want != codes.OK && status.Code(err) != tt.want {
			t.Errorf("%s: ReportSamples err = %v, want %v", name, err, tt.want)
		}
	}

	// The other services take calls without a token.
	plain := h.dial(t)
	if _, err := inventoryv1.NewQueryServiceClient(plain).ListNodes(ctx, &inventoryv1.ListNodesRequest{}); err != nil {
		t.Errorf("ListNodes without a token: %v", err)
	}
	if _, err := inventoryv1.NewSettingsServiceClient(plain).ListSettings(ctx, &inventoryv1.ListSettingsRequest{}); err != nil {
		t.Errorf("ListSettings without a token: %v", err)
	}
}
