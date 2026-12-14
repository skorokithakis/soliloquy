package db

import (
	"context"
	"errors"
	"testing"
	"time"
)

// TestGoogleSubjectLifecycle covers the unique link and the states a member can
// be in. The cases matter because a disabled member keeps the link while no
// lookup returns them, so the column's uniqueness and the lookup must agree.
func TestGoogleSubjectLifecycle(t *testing.T) {
	database := migratedTestDB(t)
	ctx := context.Background()
	now := time.Unix(1_700_000_000, 0).UTC()

	alice, err := database.CreateUser(ctx, "alice", "hash", false, nil, now)
	if err != nil {
		t.Fatalf("create alice: %v", err)
	}
	bob, err := database.CreateUser(ctx, "bob", "hash", false, nil, now)
	if err != nil {
		t.Fatalf("create bob: %v", err)
	}

	if err := database.SetGoogleSubject(ctx, alice.ID, "subject-alice"); err != nil {
		t.Fatalf("set alice's subject: %v", err)
	}
	user, err := database.ActiveUserByGoogleSubject(ctx, "subject-alice")
	if err != nil || user == nil || user.ID != alice.ID {
		t.Fatalf("ActiveUserByGoogleSubject = %v, %v; want alice", user, err)
	}

	if err := database.SetGoogleSubject(ctx, bob.ID, "subject-alice"); !errors.Is(err, ErrGoogleSubjectTaken) {
		t.Fatalf("sharing a subject error = %v, want ErrGoogleSubjectTaken", err)
	}

	if user, err := database.ActiveUserByGoogleSubject(ctx, ""); user != nil || err != nil {
		t.Errorf("lookup of an empty subject = %v, %v; want nil, nil", user, err)
	}

	if _, err := database.DisableUser(ctx, alice.ID, now); err != nil {
		t.Fatalf("disable alice: %v", err)
	}
	if user, err := database.ActiveUserByGoogleSubject(ctx, "subject-alice"); user != nil || err != nil {
		t.Errorf("lookup of a disabled member = %v, %v; want nil, nil", user, err)
	}
	// The link is still there, so bob cannot take it while alice is disabled.
	if err := database.SetGoogleSubject(ctx, bob.ID, "subject-alice"); !errors.Is(err, ErrGoogleSubjectTaken) {
		t.Errorf("taking a disabled member's subject error = %v, want ErrGoogleSubjectTaken", err)
	}

	if err := database.DeleteAccount(ctx, alice.ID, now); err != nil {
		t.Fatalf("delete alice: %v", err)
	}
	if err := database.SetGoogleSubject(ctx, bob.ID, "subject-alice"); err != nil {
		t.Errorf("set a deleted member's subject: %v", err)
	}
	if user, err := database.ActiveUserByGoogleSubject(ctx, "subject-alice"); err != nil || user == nil || user.ID != bob.ID {
		t.Errorf("lookup after the delete = %v, %v; want bob", user, err)
	}

	if err := database.ClearGoogleSubject(ctx, bob.ID); err != nil {
		t.Fatalf("clear bob's subject: %v", err)
	}
	if user, err := database.ActiveUserByGoogleSubject(ctx, "subject-alice"); user != nil || err != nil {
		t.Errorf("lookup after the clear = %v, %v; want nil, nil", user, err)
	}

	// A deleted account must not get a link back, and the subject it was
	// offered stays free for someone else.
	carol, err := database.CreateUser(ctx, "carol", "hash", false, nil, now)
	if err != nil {
		t.Fatalf("create carol: %v", err)
	}
	if err := database.DeleteAccount(ctx, carol.ID, now); err != nil {
		t.Fatalf("delete carol: %v", err)
	}
	if err := database.SetGoogleSubject(ctx, carol.ID, "subject-carol"); !errors.Is(err, ErrUserDeleted) {
		t.Errorf("linking a deleted account error = %v, want ErrUserDeleted", err)
	}
	if err := database.SetGoogleSubject(ctx, bob.ID, "subject-carol"); err != nil {
		t.Errorf("set the subject the deleted account was refused: %v", err)
	}
	if user, err := database.ActiveUserByGoogleSubject(ctx, "subject-carol"); err != nil || user == nil || user.ID != bob.ID {
		t.Errorf("lookup of the refused subject = %v, %v; want bob", user, err)
	}
}
