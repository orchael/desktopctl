package executionworkspace

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
)

var ErrGitUnavailable = errors.New("protected execution Git unavailable")

// GitRequest carries selectors only. The trusted broker must authorize them
// against current lifecycle state and hold the dispatch fence through completion.
type GitRequest struct {
	RequestID    string `json:"requestId"`
	Operation    string `json:"operation"`
	TenantID     string `json:"tenantId"`
	LeaseID      string `json:"leaseId"`
	Generation   int32  `json:"generation"`
	WorkspaceRef string `json:"workspaceRef"`
	Repository   string `json:"repository"`
	Branch       string `json:"branch"`
	Revision     string `json:"revision"`
	BundleSHA256 string `json:"bundleSha256,omitempty"`
	BundleBytes  int64  `json:"bundleBytes,omitempty"`
}

var bundleDigest = regexp.MustCompile("^[0-9a-f]{64}$")

var executionBranch = regexp.MustCompile("^crew/[a-z0-9][a-z0-9-]{0,79}$")

// RunGit exchanges a single validated request with the protected broker.
// Only an exact success receipt is accepted and broker diagnostics stay private.
func RunGit(ctx context.Context, request GitRequest, connect func(context.Context) (io.ReadWriteCloser, error)) error {
	if !request.valid() || (request.Operation == "import" || request.Operation == "checkout") {
		return ErrFence
	}
	return exchangeGit(ctx, request, nil, connect)
}

// ImportGit sends a bounded bundle over the authenticated broker transport.
func ImportGit(ctx context.Context, request GitRequest, bundle io.Reader, connect func(context.Context) (io.ReadWriteCloser, error)) error {
	if !request.valid() || request.Operation != "import" || bundle == nil {
		return ErrFence
	}
	return exchangeGit(ctx, request, bundle, connect)
}

func exchangeGit(ctx context.Context, request GitRequest, bundle io.Reader, connect func(context.Context) (io.ReadWriteCloser, error)) error {
	conn, err := connect(ctx)
	if err != nil {
		return ErrGitUnavailable
	}
	defer func() { _ = conn.Close() }()
	if err := json.NewEncoder(conn).Encode(request); err != nil {
		return ErrGitUnavailable
	}
	if bundle != nil {
		if _, err := io.CopyN(conn, bundle, request.BundleBytes); err != nil {
			return ErrGitUnavailable
		}
	}
	var receipt struct {
		GitRequest
		Version   int  `json:"version"`
		Completed bool `json:"completed"`
	}
	decoder := json.NewDecoder(io.LimitReader(conn, 4096))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&receipt) != nil || receipt.Version != 1 || !receipt.Completed || receipt.GitRequest != request {
		return ErrGitUnavailable
	}
	return nil
}

func (request GitRequest) valid() bool {
	switch request.Operation {
	case "checkout", "fetch", "push", "push_verified":
		if request.BundleBytes != 0 || request.BundleSHA256 != "" {
			return false
		}
	case "import":
		if request.BundleBytes < 1 || request.BundleBytes > maxExecutionBundle || !bundleDigest.MatchString(request.BundleSHA256) {
			return false
		}
	default:
		return false
	}
	if !leasePattern.MatchString(request.RequestID) || !leasePattern.MatchString(request.TenantID) ||
		!leasePattern.MatchString(request.LeaseID) || request.Generation < 1 ||
		request.WorkspaceRef != fmt.Sprintf("%s:%d", request.LeaseID, request.Generation) ||
		!repoPattern.MatchString(request.Repository) || strings.HasSuffix(request.Repository, "/.") || strings.HasSuffix(request.Repository, "/..") ||
		!executionBranch.MatchString(request.Branch) || !revisionPattern.MatchString(request.Revision) {
		return false
	}
	return true
}

// CheckoutGit verifies a bounded bundle before exposing it to the run-side
// checkout. The transport peer is authenticated by connect.
func CheckoutGit(ctx context.Context, request GitRequest, output io.Writer, connect func(context.Context) (io.ReadWriteCloser, error)) error {
	if !request.valid() || request.Operation != "checkout" || output == nil {
		return ErrFence
	}
	conn, err := connect(ctx)
	if err != nil {
		return ErrGitUnavailable
	}
	defer func() { _ = conn.Close() }()
	if err := json.NewEncoder(conn).Encode(request); err != nil {
		return ErrGitUnavailable
	}
	input := bufio.NewReader(conn)
	raw, err := input.ReadSlice('\n')
	if err != nil {
		return ErrGitUnavailable
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	var receipt gitReceipt
	if decoder.Decode(&receipt) != nil || decoder.Decode(new(any)) != io.EOF || receipt.Version != 1 ||
		receipt.Completed || receipt.GitRequest != request || receipt.ExportBytes < 1 ||
		receipt.ExportBytes > maxExecutionBundle || !bundleDigest.MatchString(receipt.ExportDigest) {
		return ErrGitUnavailable
	}
	bundle, err := os.CreateTemp("", "desktopctl-checkout-")
	if err != nil {
		return ErrGitUnavailable
	}
	defer func() { _ = bundle.Close(); _ = os.Remove(bundle.Name()) }()
	digest := sha256.New()
	if _, err := io.CopyN(io.MultiWriter(bundle, digest), input, receipt.ExportBytes); err != nil ||
		hex.EncodeToString(digest.Sum(nil)) != receipt.ExportDigest {
		return ErrGitUnavailable
	}
	if _, err := bundle.Seek(0, io.SeekStart); err != nil {
		return ErrGitUnavailable
	}
	var completion gitReceipt
	finalDecoder := json.NewDecoder(io.LimitReader(input, 4096))
	finalDecoder.DisallowUnknownFields()
	if finalDecoder.Decode(&completion) != nil ||
		completion.Version != 1 || !completion.Completed || completion.GitRequest != request ||
		completion.ExportBytes != 0 || completion.ExportDigest != "" {
		return ErrGitUnavailable
	}
	if _, err := io.Copy(output, bundle); err != nil {
		return ErrGitUnavailable
	}
	return nil
}
