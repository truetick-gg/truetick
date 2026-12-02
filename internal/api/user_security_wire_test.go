package api

import (
	"strings"
	"testing"

	"google.golang.org/protobuf/encoding/protojson"

	pb "mchost/internal/genpb/controlplane/v1"
)

// TestAccountSecurityResponseMemberRoleWireShape proves — rather than assumes —
// what protojson actually emits for AccountSecurityResponse.member_role now
// that it is `optional string` (explicit presence). This is the exact
// marshaler configuration cmd/controlplane's grpc-gateway mux uses
// (runtime.NewServeMux's default: protojson.MarshalOptions{EmitUnpopulated:
// true}) — EmitUnpopulated forces zero-value EMISSION for ordinary
// (implicit-presence) fields, which is why plain `string member_role = 3`
// would have emitted "" on every response regardless of whether it was ever
// set. The question this test answers: does explicit presence (`optional`)
// survive that override, i.e. does an UNSET optional field still come out
// omitted even with EmitUnpopulated:true? If it doesn't, the skew-safety
// design in session.ts (absent -> keep the cookie's role) is unbuildable on
// this wire, and that would need to be reported, not shipped over.
func TestAccountSecurityResponseMemberRoleWireShape(t *testing.T) {
	marshal := protojson.MarshalOptions{EmitUnpopulated: true}

	t.Run("field unset (nil pointer) is omitted from the JSON, even under EmitUnpopulated", func(t *testing.T) {
		resp := &pb.AccountSecurityResponse{Role: "user", SessionEpoch: 7} // MemberRole left nil
		b, err := marshal.Marshal(resp)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		js := string(b)
		if strings.Contains(js, "memberRole") {
			t.Fatalf("expected memberRole key ABSENT for an unset optional field, got: %s", js)
		}
	})

	t.Run("field explicitly set to empty string is present in the JSON as \"\"", func(t *testing.T) {
		empty := ""
		resp := &pb.AccountSecurityResponse{Role: "user", SessionEpoch: 7, MemberRole: &empty}
		b, err := marshal.Marshal(resp)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		js := string(b)
		if !strings.Contains(js, `"memberRole":""`) {
			t.Fatalf("expected memberRole PRESENT as \"\", got: %s", js)
		}
	})

	t.Run("field explicitly set to a role is present with its value", func(t *testing.T) {
		role := "owner"
		resp := &pb.AccountSecurityResponse{Role: "user", SessionEpoch: 7, MemberRole: &role}
		b, err := marshal.Marshal(resp)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		js := string(b)
		if !strings.Contains(js, `"memberRole":"owner"`) {
			t.Fatalf("expected memberRole PRESENT as \"owner\", got: %s", js)
		}
	})
}
