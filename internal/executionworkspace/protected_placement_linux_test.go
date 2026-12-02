package executionworkspace

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"
)

func TestProtectedPlacementRequiresExactLiveGate(t *testing.T) {
	args := []string{"fixture", "--session"}
	binding := ProtectedRunBinding{
		Workspace:   Request{LeaseID: "11111111-1111-1111-1111-111111111111", Generation: 1, Repository: "biokeytic-io/release-board", BaseRevision: strings.Repeat("a", 40)},
		WorkspaceID: "22222222-2222-2222-2222-222222222222", EffectID: "33333333-3333-3333-3333-333333333333",
		SessionID: "44444444-4444-4444-4444-444444444444", AttemptID: "55555555-5555-5555-5555-555555555555",
		PayloadSHA256: protectedBridgePayload(args),
	}
	ctx := context.Background()
	if !validProtectedRunBinding(binding) || protectedBridgePayload([]string{"different"}) == binding.PayloadSHA256 {
		t.Fatal("expected exact valid fixture and different digest for changed command")
	}
	if run, err := PlaceProtectedBridgeRun(ctx, binding, args, nil); run != nil || err == nil {
		t.Fatal("placement proceeded without a gate")
	}
	unexpected := func(context.Context, ProtectedRunBinding, func(context.Context) error) error {
		t.Fatal("invalid placement reached the gate")
		return nil
	}
	if run, err := PlaceProtectedBridgeRun(ctx, binding, []string{"different"}, unexpected); run != nil || err == nil {
		t.Fatal("substituted payload reached placement")
	}
	binding.WorkspaceID = binding.Workspace.LeaseID
	if run, err := PlaceProtectedBridgeRun(ctx, binding, args, unexpected); run != nil || err == nil {
		t.Fatal("lease ID used as workspace authority")
	}
	if protectedPlacementCurrent(ctx, ctx) {
		t.Fatal("unbounded gate accepted")
	}
	held, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	if !protectedPlacementCurrent(ctx, held) {
		t.Fatal("live limited gate rejected")
	}
	cancel()
	if protectedPlacementCurrent(ctx, held) {
		t.Fatal("cancelled gate accepted")
	}
	broad, stop := context.WithTimeout(ctx, time.Minute)
	defer stop()
	if protectedPlacementCurrent(ctx, broad) {
		t.Fatal("oversized gate accepted")
	}
}

func TestAtomicBridgeCommandNeverFallsBack(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "synthetic-private-fixture")
	dir := t.TempDir()
	fd, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = fd.Close() }()
	cmd := atomicBridgeCommand(nil, dir, int(fd.Fd()), 1001, 1002)
	attr := cmd.SysProcAttr
	if cmd.Path != bridgeRunExecutable || cmd.Dir != dir || !attr.UseCgroupFD || attr.CgroupFD != int(fd.Fd()) ||
		attr.Credential.Uid != 1001 || attr.Credential.Gid != 1002 ||
		len(attr.Credential.Groups) != 0 || attr.Credential.NoSetGroups ||
		len(cmd.ExtraFiles) != 0 || strings.Contains(strings.Join(cmd.Env, "\n"), "OPENAI_API_KEY") {
		t.Fatal("unexpected isolated command attributes")
	}
	// Use a benign existing binary and omit test credentials. The kernel must
	// reject the ordinary directory FD. /usr/bin/true must never start.
	cmd.Path = "/usr/bin/true"
	cmd.Args = []string{cmd.Path}
	attr.Credential = nil
	if err := cmd.Start(); err == nil {
		_ = cmd.Wait()
		t.Fatal("kernel placement fell back to an ordinary process")
	}
	if cmd.Process != nil {
		t.Fatal("a child was published after failed placement")
	}
}
