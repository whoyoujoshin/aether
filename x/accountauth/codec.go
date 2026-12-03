package accountauth

import (
	"fmt"

	cdctypes "github.com/cosmos/cosmos-sdk/codec/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
)

// UnpackInterfaces implements codectypes.UnpackInterfacesMessage, the
// same way x/authz's own MsgExec does for its Msgs field: without this,
// each Any's GetCachedValue() is nil after the tx decoder runs, since
// gogoproto doesn't unpack a bare `repeated google.protobuf.Any` field
// on its own.
func (msg MsgExecAuthenticated) UnpackInterfaces(unpacker cdctypes.AnyUnpacker) error {
	for _, any := range msg.Msgs {
		var m sdk.Msg
		if err := unpacker.UnpackAny(any, &m); err != nil {
			return err
		}
	}
	return nil
}

// GetMessages returns the messages MsgExecAuthenticated carries, as
// authz's MsgExec does, so a check that walks nested messages (the
// governance spread lock) sees inside it.
func (msg MsgExecAuthenticated) GetMessages() ([]sdk.Msg, error) {
	msgs := make([]sdk.Msg, len(msg.Msgs))
	for i, any := range msg.Msgs {
		m, ok := any.GetCachedValue().(sdk.Msg)
		if !ok {
			return nil, fmt.Errorf("message %d of MsgExecAuthenticated isn't unpacked", i)
		}
		msgs[i] = m
	}
	return msgs, nil
}
