package agentauth

import (
	"github.com/cosmos/cosmos-sdk/codec"
	cdctypes "github.com/cosmos/cosmos-sdk/codec/types"
	"github.com/cosmos/cosmos-sdk/x/authz"
)

// AuthorizationURL is the Any type URL of a CappedSendAuthorization.
const AuthorizationURL = "/aether.agentauth.v1.CappedSendAuthorization"

// RegisterLegacyAminoCodec is a no-op. Grants are protobuf Anys; Aether
// transactions are not amino-encoded.
func RegisterLegacyAminoCodec(*codec.LegacyAmino) {}

// RegisterInterfaces registers CappedSendAuthorization as an
// authz.Authorization. The Authorization interface itself must already
// be registered (the SDK's std.RegisterInterfaces does that).
func RegisterInterfaces(registry cdctypes.InterfaceRegistry) {
	registry.RegisterImplementations((*authz.Authorization)(nil), &CappedSendAuthorization{})
}
