package executionworkspace

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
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
}

var executionBranch = regexp.MustCompile("^crew/[a-z0-9][a-z0-9-]{0,79}$")

// RunGit exchanges a single validated request with the protected broker.
// Only an exact success receipt is accepted and broker diagnostics stay private.
func RunGit(ctx context.Context, request GitRequest, connect func(context.Context) (io.ReadWriteCloser, error)) error {
	if !request.valid() {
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
	case "checkout", "fetch", "push":
	default:
		return false
	}
	if !leasePattern.MatchString(request.RequestID) || !leasePattern.MatchString(request.TenantID) ||
		!leasePattern.MatchString(request.LeaseID) || request.Generation < 1 ||
		request.WorkspaceRef != fmt.Sprintf("%s:%d", request.LeaseID, request.Generation) ||
		!repoPattern.MatchString(request.Repository) ||
		!executionBranch.MatchString(request.Branch) || !revisionPattern.MatchString(request.Revision) {
		return false
	}
	return true
}
