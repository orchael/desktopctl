package cmd

import (
	"context"
	"errors"
	"io"
	"testing"

	"github.com/orchael/desktopctl/internal/desktop"
	"github.com/orchael/desktopctl/internal/provision"
	"github.com/orchael/desktopctl/internal/pulumi"
	"github.com/orchael/desktopctl/internal/store"
)

type fakeDestroyRunner struct{ err error }

func (f fakeDestroyRunner) Destroy(context.Context, *pulumi.StackRef, io.Writer) error { return f.err }

func TestCleanupCreateAttemptReturnsDestroyFailure(t *testing.T) {
	ref := &pulumi.StackRef{StackName: "desktop-d-0123abcd"}
	if err := cleanupCreateAttempt(context.Background(), fakeDestroyRunner{}, ref, "d-0123abcd", errors.New("up failed")); err != nil {
		t.Fatalf("successful cleanup: %v", err)
	}
	if err := cleanupCreateAttempt(context.Background(), fakeDestroyRunner{err: errors.New("destroy failed")}, ref, "d-0123abcd", errors.New("up failed")); err == nil {
		t.Fatal("destroy failure was lost")
	}
}

type failingDeleteStore struct {
	store.Store
	err error
}

func (s failingDeleteStore) Delete(context.Context, string) error { return s.err }

type failingUpdateStore struct {
	store.Store
	err error
}

func (s failingUpdateStore) Update(context.Context, *store.Desktop) error { return s.err }

func TestFallbackPersistenceFailureReleasesWorkspaceAndRecord(t *testing.T) {
	ctx := context.Background()
	const id = "d-0123abcd"
	const name = "factory-dev"
	base := store.NewInMemoryStore()
	if err := base.CreateWorkspace(ctx, &store.Workspace{Environment: "dev", WorkspaceName: name, State: store.WorkspaceStateAvailable}); err != nil {
		t.Fatal(err)
	}
	if err := base.AttachWorkspace(ctx, "dev", name, id, "desktop-one"); err != nil {
		t.Fatal(err)
	}
	if err := base.Create(ctx, &store.Desktop{DesktopID: id, RestoreSpec: &store.RestoreSpec{Config: map[string]string{}}}); err != nil {
		t.Fatal(err)
	}
	s := failingUpdateStore{Store: base, err: errors.New("DynamoDB update failed")}
	persistErr := persistCreateCandidate(ctx, s, id, "m7i.2xlarge", "subnet-next", 200, "new", &provision.BootstrapConfig{})
	if !errors.Is(persistErr, s.err) {
		t.Fatalf("persist error = %v, want %v", persistErr, s.err)
	}
	err := finishFailedCreate(ctx, desktop.NewManager(s), s, base, true, "dev", name, id, persistErr, nil)
	if err == nil {
		t.Fatal("expected create failure")
	}
	if _, err := base.Get(ctx, id); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("fleet record remains after fallback failure: %v", err)
	}
	workspace, err := base.GetWorkspace(ctx, "dev", name)
	if err != nil {
		t.Fatal(err)
	}
	if workspace.State != store.WorkspaceStateAvailable || workspace.AttachedDesktopID != "" {
		t.Fatalf("workspace remains reserved after fallback failure: %+v", workspace)
	}
}

func TestFinalizeCreateFailureRetainsRecordOnCleanupOrDeleteFailure(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name       string
		cleanupErr error
		deleteErr  error
		wantRecord bool
	}{
		{name: "clean", wantRecord: false},
		{name: "cleanup failed", cleanupErr: errors.New("instance still running"), wantRecord: true},
		{name: "delete failed", deleteErr: errors.New("DynamoDB unavailable"), wantRecord: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := store.NewInMemoryStore()
			id := "d-0123abcd"
			if err := base.Create(ctx, &store.Desktop{DesktopID: id}); err != nil {
				t.Fatal(err)
			}
			var s store.Store = base
			if tc.deleteErr != nil {
				s = failingDeleteStore{Store: base, err: tc.deleteErr}
			}
			err := finalizeCreateFailure(ctx, s, nil, false, "dev", "", id, errors.New("create failed"), tc.cleanupErr)
			if err == nil {
				t.Fatal("expected create error")
			}
			_, getErr := base.Get(ctx, id)
			if got := getErr == nil; got != tc.wantRecord {
				t.Fatalf("record retained = %v, want %v", got, tc.wantRecord)
			}
		})
	}
}

func TestPersistPrelaunchedInstanceSurvivesCleanupFailure(t *testing.T) {
	ctx := context.Background()
	s := store.NewInMemoryStore()
	const id = "d-0123abcd"
	if err := s.Create(ctx, &store.Desktop{DesktopID: id, NestedVirt: true}); err != nil {
		t.Fatal(err)
	}
	if err := persistPrelaunchedInstance(ctx, s, id, "i-123"); err != nil {
		t.Fatal(err)
	}
	if err := finalizeCreateFailure(ctx, s, nil, false, "dev", "", id, errors.New("waiter failed"), errors.New("terminate failed")); err == nil {
		t.Fatal("expected create failure")
	}
	d, err := s.Get(ctx, id)
	if err != nil || d.InstanceID != "i-123" {
		t.Fatalf("retained instance = %#v, error = %v", d, err)
	}
}

func TestCompleteNestedLaunchPersistsBeforeWait(t *testing.T) {
	ctx := context.Background()
	s := store.NewInMemoryStore()
	const id = "d-0123abcd"
	if err := s.Create(ctx, &store.Desktop{DesktopID: id, NestedVirt: true}); err != nil {
		t.Fatal(err)
	}
	gotID, err := completeNestedLaunch("i-123", func(instanceID string) error {
		return persistPrelaunchedInstance(ctx, s, id, instanceID)
	}, func(instanceID string) error {
		d, getErr := s.Get(ctx, id)
		if getErr != nil || d.InstanceID != instanceID {
			t.Fatalf("instance was not persisted before waiter: desktop=%#v error=%v", d, getErr)
		}
		return errors.New("wait interrupted")
	})
	if gotID != "i-123" || err == nil {
		t.Fatalf("got ID %q, error %v", gotID, err)
	}
}
