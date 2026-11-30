package executionworkspace

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"

	"golang.org/x/sys/unix"
)

const receiptKeyProofDomain = "desktops-execution-receipt-key-proof-v1\n"

type ReceiptKeyBinding struct {
	OperationID          string `json:"operationId"`
	Challenge            string `json:"challenge"`
	TenantID             string `json:"tenantId"`
	ProvisionJobID       string `json:"provisionJobId"`
	BindJobID            string `json:"bindJobId"`
	LeaseID              string `json:"leaseId"`
	Generation           int32  `json:"generation"`
	InstanceID           string `json:"instanceId"`
	DeviceID             string `json:"deviceId"`
	ImageID              string `json:"imageId"`
	BridgeOrganizationID string `json:"bridgeOrganizationId"`
	BridgeInstallationID string `json:"bridgeInstallationId"`
}
type ReceiptKeyProof struct {
	ReceiptKeyBinding
	PublicKey string `json:"publicKey"`
	Signature string `json:"signature"`
}

var receiptImage = regexp.MustCompile(`^ami-[0-9a-f]{8}([0-9a-f]{9})?$`)

func (b ReceiptKeyBinding) valid() bool {
	for _, field := range []string{b.OperationID, b.TenantID, b.ProvisionJobID, b.BindJobID, b.LeaseID, b.BridgeOrganizationID, b.BridgeInstallationID} {
		if !leasePattern.MatchString(field) {
			return false
		}
	}
	return bundleDigest.MatchString(b.Challenge) && b.Generation > 0 && hostInstance.MatchString(b.InstanceID) &&
		receiptImage.MatchString(b.ImageID) && len(b.DeviceID) > 0 && len(b.DeviceID) <= 256
}

// ProvisionReceiptKey creates a root-protected candidate for the bound
// installation. It cannot attest that Bridge has consumed it as its signer.
func ProvisionReceiptKey(ctx context.Context, binding ReceiptKeyBinding, instanceID, imageID string) (ReceiptKeyProof, error) {
	if !binding.valid() || binding.InstanceID != instanceID || binding.ImageID != imageID || os.Geteuid() != 0 {
		return ReceiptKeyProof{}, ErrIsolationProbe
	}
	if err := ProbeRunIsolation(ctx); err != nil {
		return ReceiptKeyProof{}, ErrIsolationProbe
	}
	return prepareReceiptKey("/var/lib/desktopctl/execution-git/receipt-keys", binding)
}

type storedReceiptKey struct {
	Binding ReceiptKeyBinding `json:"binding"`
	Seed    string            `json:"seed"`
}

func prepareReceiptKey(directory string, binding ReceiptKeyBinding) (ReceiptKeyProof, error) {
	if !binding.valid() {
		return ReceiptKeyProof{}, ErrIsolationProbe
	}
	root := GitBroker{LedgerRoot: directory}
	if !root.privateLedger() {
		return ReceiptKeyProof{}, ErrIsolationProbe
	}
	target := filepath.Join(directory, binding.OperationID+".json")
	_, key, err := ed25519.GenerateKey(nil)
	if err != nil {
		return ReceiptKeyProof{}, ErrIsolationProbe
	}
	defer clear(key)
	seed := key.Seed()
	defer clear(seed)
	file, err := os.CreateTemp(directory, ".receipt-key-")
	if err != nil {
		return ReceiptKeyProof{}, ErrIsolationProbe
	}
	defer func() { _ = file.Close(); _ = os.Remove(file.Name()) }()
	if json.NewEncoder(file).Encode(storedReceiptKey{Binding: binding, Seed: base64.StdEncoding.EncodeToString(seed)}) != nil || file.Sync() != nil {
		return ReceiptKeyProof{}, ErrIsolationProbe
	}
	if err := os.Link(file.Name(), target); err != nil && !errors.Is(err, os.ErrExist) {
		return ReceiptKeyProof{}, ErrIsolationProbe
	}
	if syncGitDirectory(directory) != nil {
		return ReceiptKeyProof{}, ErrIsolationProbe
	}
	data, err := readReceiptKeyFile(target)
	if err != nil {
		return ReceiptKeyProof{}, ErrIsolationProbe
	}
	defer clear(data)
	var persisted storedReceiptKey
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&persisted) != nil || decoder.Decode(new(any)) != io.EOF || persisted.Binding != binding {
		return ReceiptKeyProof{}, ErrIsolationProbe
	}
	actualSeed, err := base64.StdEncoding.Strict().DecodeString(persisted.Seed)
	if err != nil || len(actualSeed) != ed25519.SeedSize {
		return ReceiptKeyProof{}, ErrIsolationProbe
	}
	defer clear(actualSeed)
	actual := ed25519.NewKeyFromSeed(actualSeed)
	defer clear(actual)
	public := base64.StdEncoding.EncodeToString(actual[ed25519.SeedSize:])
	encoded, err := json.Marshal(struct {
		ReceiptKeyBinding
		PublicKey string `json:"publicKey"`
	}{binding, public})
	if err != nil {
		return ReceiptKeyProof{}, ErrIsolationProbe
	}
	return ReceiptKeyProof{ReceiptKeyBinding: binding, PublicKey: public,
		Signature: base64.StdEncoding.EncodeToString(ed25519.Sign(actual, append([]byte(receiptKeyProofDomain), encoded...))),
	}, nil
}

func readReceiptKeyFile(path string) ([]byte, error) {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, ErrIsolationProbe
	}
	file := os.NewFile(uintptr(fd), path)
	defer func() { _ = file.Close() }()
	var info unix.Stat_t
	if unix.Fstat(fd, &info) != nil || info.Uid != uint32(os.Geteuid()) ||
		info.Mode&unix.S_IFMT != unix.S_IFREG || info.Mode&0777 != 0600 || info.Size > 4096 {
		return nil, ErrIsolationProbe
	}
	data, err := io.ReadAll(io.LimitReader(file, 4097))
	if err != nil || len(data) > 4096 {
		return nil, ErrIsolationProbe
	}
	return data, nil
}
