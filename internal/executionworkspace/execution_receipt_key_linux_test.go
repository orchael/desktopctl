package executionworkspace

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRootReceiptKeyReplayAndBinding(t *testing.T) {
	directory := t.TempDir()
	if err := os.Chmod(directory, 0700); err != nil {
		t.Fatal(err)
	}
	const id = "11111111-1111-4111-8111-111111111111"
	binding := ReceiptKeyBinding{
		OperationID: id, Challenge: strings.Repeat("a", 64), TenantID: id, ProvisionJobID: id, BindJobID: id,
		LeaseID: id, Generation: 1, InstanceID: "i-12345678901234567", DeviceID: "fixture<&>",
		ImageID: "ami-12345678901234567", BridgeOrganizationID: id, BridgeInstallationID: id,
	}
	first, err := prepareReceiptKey(directory, binding)
	if err != nil {
		t.Fatal(err)
	}
	second, err := prepareReceiptKey(directory, binding)
	if err != nil || first != second {
		t.Fatal("lost response did not reconcile original key")
	}
	path := filepath.Join(directory, id+".json")
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("receipt signing seed was not private")
	}
	raw, err := json.Marshal(struct {
		ReceiptKeyBinding
		PublicKey string `json:"publicKey"`
	}{binding, first.PublicKey})
	if err != nil {
		t.Fatal(err)
	}
	key, err := base64.StdEncoding.DecodeString(first.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	signature, err := base64.StdEncoding.DecodeString(first.Signature)
	if err != nil || !ed25519.Verify(key, append([]byte(receiptKeyProofDomain), raw...), signature) {
		t.Fatal("invalid public proof")
	}
	binding.Generation++
	if _, err := prepareReceiptKey(directory, binding); err != ErrIsolationProbe {
		t.Fatal("changed generation replaced the stored key")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/dev/null", path); err != nil {
		t.Fatal(err)
	}
	if _, err := prepareReceiptKey(directory, binding); err != ErrIsolationProbe {
		t.Fatal("symbolic link accepted")
	}
}
