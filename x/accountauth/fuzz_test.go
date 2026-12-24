package accountauth

import (
	"testing"

	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	"github.com/cosmos/gogoproto/proto"

	"github.com/whoyoujoshin/aether/crypto/mldsa"
)

func FuzzGuardianExecSigningBytes(f *testing.F) {
	f.Add("aether-1", "aether1account", uint64(1), uint64(0), []byte("msg"))
	f.Add("", "", uint64(0), uint64(0), []byte{})
	f.Fuzz(func(t *testing.T, chain, account string, id, seq uint64, raw []byte) {
		any := &codectypes.Any{TypeUrl: "/cosmos.bank.v1beta1.MsgSend", Value: raw}
		a := GuardianExecSigningBytes(chain, account, id, seq, []*codectypes.Any{any})
		b := GuardianExecSigningBytes(chain, account, id, seq, []*codectypes.Any{any})
		if len(a) != 32 || string(a) != string(b) {
			t.Fatal("signing bytes not a stable sha256")
		}
		c := GuardianExecSigningBytes(chain, account, id, seq+1, []*codectypes.Any{any})
		if string(a) == string(c) && seq+1 != seq {
			t.Fatal("sequence not bound")
		}
	})
}

func FuzzSessionNeverDelegable(f *testing.F) {
	f.Add("/cosmos.bank.v1beta1.MsgSend")
	f.Add("/cosmos.authz.v1beta1.MsgGrant")
	f.Add("")
	f.Fuzz(func(t *testing.T, typeURL string) {
		_, a := SessionNeverDelegable(typeURL)
		_, b := SessionNeverDelegable(typeURL)
		if a != b {
			t.Fatal("SessionNeverDelegable not deterministic")
		}
	})
}

func FuzzRegisterAuthenticator(f *testing.F) {
	f.Add([]byte{})
	f.Add([]byte{0x0a, 0x00})
	f.Fuzz(func(t *testing.T, raw []byte) {
		ms, _, ctx := setupMsgServer(t)
		ctx = ctx.WithBlockHeight(SessionKeyCapHeight)
		msg := &MsgRegisterAuthenticator{}
		if err := proto.Unmarshal(raw, msg); err != nil {
			return
		}
		defer func() {
			if r := recover(); r != nil {
				t.Fatalf("RegisterAuthenticator panicked on %x: %v", raw, r)
			}
		}()
		_, _ = ms.RegisterAuthenticator(ctx, msg)
	})
}

func FuzzExecAuthenticated(f *testing.F) {
	f.Add([]byte{})
	f.Fuzz(func(t *testing.T, raw []byte) {
		ms, keeper, ctx := setupMsgServer(t)
		ctx = ctx.WithBlockHeight(SessionKeyCapHeight)
		bank := &fakeBank{coins: map[string]sdk.Coins{}}
		keeper.router = fakeSpendRouter{bank: bank}
		keeper = keeper.WithBankKeeper(bank)
		ms = NewMsgServerImpl(keeper)

		msg := &MsgExecAuthenticated{}
		if err := proto.Unmarshal(raw, msg); err != nil {
			// still try a well-formed empty exec
			msg = &MsgExecAuthenticated{Signer: "x", Account: "y"}
		}
		defer func() {
			if r := recover(); r != nil {
				t.Fatalf("ExecAuthenticated panicked on %x: %v", raw, r)
			}
		}()
		_, _ = ms.ExecAuthenticated(ctx, msg)
	})
}

func FuzzSessionSpend(f *testing.F) {
	f.Add(int64(100), int64(40), int64(5), int64(5))
	f.Fuzz(func(t *testing.T, beforeUaeth, afterUaeth, beforeOther, afterOther int64) {
		if beforeUaeth < 0 || afterUaeth < 0 || beforeOther < 0 || afterOther < 0 {
			return
		}
		before := sdk.NewCoins(sdk.NewInt64Coin("uaeth", beforeUaeth), sdk.NewInt64Coin("usdc", beforeOther))
		after := sdk.NewCoins(sdk.NewInt64Coin("uaeth", afterUaeth), sdk.NewInt64Coin("usdc", afterOther))
		spent, err := sessionSpend(before, after)
		if afterOther < beforeOther {
			if err == nil {
				t.Fatal("other-denom spend accepted")
			}
			return
		}
		if err != nil {
			t.Fatalf("uaeth-only change refused: %v", err)
		}
		if afterUaeth < beforeUaeth {
			if !spent.Equal(sdk.NewInt64Coin("uaeth", beforeUaeth-afterUaeth).Amount) {
				t.Fatalf("spent %s, want %d", spent, beforeUaeth-afterUaeth)
			}
		} else if !spent.IsZero() {
			t.Fatalf("incoming funds counted as spend: %s", spent)
		}
	})
}

func FuzzGuardianThresholdExec(f *testing.F) {
	f.Add(uint32(1), uint8(1), true)
	f.Add(uint32(2), uint8(1), true)
	f.Add(uint32(1), uint8(2), false)
	f.Fuzz(func(t *testing.T, threshold uint32, copies uint8, valid bool) {
		if copies > 8 {
			copies = 8
		}
		ms, _, ctx := setupMsgServer(t)
		account := sdk.AccAddress("account_____________")
		privs := make([]*mldsa.PrivKey, 0, 3)
		pubs := make([][]byte, 0, 3)
		for i := 0; i < 3; i++ {
			priv, pub, _ := genSessionKey(t)
			pubs = append(pubs, pub)
			privs = append(privs, priv)
		}
		if threshold == 0 {
			threshold = 1
		}
		if threshold > 3 {
			threshold = 3
		}
		res, err := ms.RegisterAuthenticator(ctx, &MsgRegisterAuthenticator{
			Account: account.String(),
			Authenticator: &Authenticator{Kind: &Authenticator_GuardianThreshold{GuardianThreshold: &GuardianThreshold{
				GuardianPubkeys: pubs, Threshold: threshold,
			}}},
		})
		if err != nil {
			t.Fatal(err)
		}
		send := anyOfFuzz(t, &banktypes.MsgSend{FromAddress: account.String(), ToAddress: account.String(), Amount: sdk.NewCoins(sdk.NewInt64Coin("uaeth", 1))})
		exec := &MsgExecAuthenticated{Account: account.String(), Signer: account.String(), AuthenticatorId: res.Id, Msgs: []*codectypes.Any{send}}
		signing := GuardianExecSigningBytes(ctx.ChainID(), account.String(), res.Id, 0, exec.Msgs)
		for i := uint8(0); i < copies; i++ {
			sig, err := privs[0].Sign(signing)
			if err != nil {
				t.Fatal(err)
			}
			if !valid {
				sig[0] ^= 0xff
			}
			exec.GuardianSignatures = append(exec.GuardianSignatures, &GuardianSignature{Pubkey: pubs[0], Signature: sig})
		}
		_, err = ms.ExecAuthenticated(ctx, exec)
		need := int(threshold)
		got := 0
		if valid && copies > 0 {
			got = 1 // distinct keys: copies of one guardian count once
		}
		if got >= need && err != nil {
			t.Fatalf("threshold met but exec failed: %v", err)
		}
		if got < need && err == nil {
			t.Fatal("threshold not met but exec succeeded")
		}
	})
}

func anyOfFuzz(t *testing.T, m sdk.Msg) *codectypes.Any {
	t.Helper()
	any, err := codectypes.NewAnyWithValue(m)
	if err != nil {
		t.Fatal(err)
	}
	return any
}
