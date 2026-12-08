package wallet

import (
	"bufio"
	"os"
	"path/filepath"
	"testing"

	"github.com/cosmos/cosmos-sdk/codec"
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	cryptocodec "github.com/cosmos/cosmos-sdk/crypto/codec"
	"github.com/cosmos/cosmos-sdk/crypto/hd"
	"github.com/cosmos/cosmos-sdk/crypto/keyring"
)

// The passphrase file must feed the keyring without touching os.Stdin,
// whatever stdin is (closed or invalid under a Windows scheduled task),
// and tolerate a CRLF line ending as PowerShell writes it.
func TestKeyringInputFromFileIgnoresStdin(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pass")
	if err := os.WriteFile(path, []byte("correct-horse-battery\r\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(KeyringPassphraseFileEnv, path)
	old := os.Stdin
	os.Stdin = nil
	defer func() { os.Stdin = old }()
	in, err := KeyringInput(keyring.BackendFile)
	if err != nil {
		t.Fatal(err)
	}
	if in == nil || in == os.Stdin {
		t.Fatal("KeyringInput fell back to stdin")
	}
	br := bufio.NewReader(in)
	for i := 0; i < 3; i++ {
		line, err := br.ReadString('\n')
		if err != nil || line != "correct-horse-battery\n" {
			t.Fatalf("read %d: %q %v", i, line, err)
		}
	}
}

// Two file keyrings with different passphrases, each opened from its own
// file (cmd/relayer's -aether- and -cparty-keyring-passphrase-file): each
// opens with its own, and the other's passphrase is refused.
func TestKeyringInputFile_TwoKeyrings(t *testing.T) {
	reg := codectypes.NewInterfaceRegistry()
	cryptocodec.RegisterInterfaces(reg)
	cdc := codec.NewProtoCodec(reg)
	t.Setenv(KeyringPassphraseFileEnv, "")
	dir := t.TempDir()
	write := func(name, pass string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(pass+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	passA, passB := write("a.pass", "first-passphrase"), write("b.pass", "second-passphrase")
	homeA, homeB := filepath.Join(dir, "a"), filepath.Join(dir, "b")
	open := func(home, passFile string) (keyring.Keyring, error) {
		in, err := KeyringInputFile(keyring.BackendFile, passFile)
		if err != nil {
			return nil, err
		}
		return NewKeyring("test", keyring.BackendFile, home, in, cdc)
	}
	for _, c := range []struct{ home, pass string }{{homeA, passA}, {homeB, passB}} {
		kr, err := open(c.home, c.pass)
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := kr.NewMnemonic("relayer", keyring.English, hd.CreateHDPath(118, 0, 0).String(), "", hd.Secp256k1); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct{ home, pass string }{{homeA, passA}, {homeB, passB}} {
		kr, err := open(c.home, c.pass)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := kr.Key("relayer"); err != nil {
			t.Fatalf("%s with its own passphrase: %v", c.home, err)
		}
	}
	kr, err := open(homeA, passB)
	if err == nil {
		_, err = kr.Key("relayer")
	}
	if err == nil {
		t.Fatal("keyring A opened with B's passphrase")
	}
	if in, err := KeyringInputFile(keyring.BackendFile, ""); err != nil || in != os.Stdin {
		t.Fatalf("empty path: %v %v", in, err)
	}
}
