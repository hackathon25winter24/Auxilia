package gormv2

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	game "auxilia/domain/gamev2"
	"auxilia/domain/model"
	"github.com/google/uuid"
)

func TestCreateTestValidatesAndPersistsBothSelections(t *testing.T) {
	s, ids, _ := testStore(t)
	ctx := context.Background()
	left := []string{"wellbulus", "jude", "nadia"}
	right := []string{"verbulus", "aoi", "sena"}
	for _, invalid := range [][]string{
		{"sophie", "jude"},
		{"sophie", "jude", "nadia", "sena"},
		{"unknown", "jude", "nadia"},
		{"wellbulus", "verbulus", "nadia"},
	} {
		if _, err := s.CreateTest(ctx, ids[0], invalid, right); !errors.Is(err, game.ErrInvalidAction) {
			t.Fatalf("invalid left selection %v: %v", invalid, err)
		}
		if _, err := s.CreateTest(ctx, ids[0], left, invalid); !errors.Is(err, game.ErrInvalidAction) {
			t.Fatalf("invalid right selection %v: %v", invalid, err)
		}
	}
	var count int64
	if err := s.DB.Model(&Match{}).Count(&count).Error; err != nil || count != 0 {
		t.Fatalf("matches after invalid requests: %d, %v", count, err)
	}

	created, err := s.CreateTest(ctx, ids[0], left, right)
	if err != nil {
		t.Fatal(err)
	}
	matchID := created.Match.ID
	v, err := s.Read(ctx, matchID, ids[0])
	if err != nil {
		t.Fatal(err)
	}
	if v.Match.RoomID != 0 || !v.Match.Started || v.Match.Finished || v.State.TestOwnerID != ids[0] {
		t.Fatalf("unexpected stored test match: room=%d started=%v finished=%v owner=%q", v.Match.RoomID, v.Match.Started, v.Match.Finished, v.State.TestOwnerID)
	}
	if !slices.Equal(v.Selections[0], []string{"verbulus", "jude", "nadia"}) || !slices.Equal(v.Selections[1], right) {
		t.Fatalf("stored selections = %v", v.Selections)
	}
	logs, err := s.Logs(ctx, matchID, ids[0], 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(logs) != 1 || logs[0].Sequence != 1 || logs[0].ActionType != "CREATED" || logs[0].PlayerID != ids[0] || logs[0].AfterJSON != v.Match.StateJSON {
		t.Fatalf("unexpected creation history: %v", logs)
	}
}

func TestTestMatchExpiryAndSyntheticPlayerAccess(t *testing.T) {
	s, ids, _ := testStore(t)
	ctx := context.Background()
	team := []string{"sophie", "jude", "nadia"}
	// Give the owner's synthetic left-side ID the same value as another user's ID.
	other := model.User{ID: uuid.MustParse("17caba2d-14df-450b-a640-894b090e0221"), Name: "other"}
	if err := s.DB.Create(&other).Error; err != nil {
		t.Fatal(err)
	}
	otherID := other.ID.String()
	if err := s.DB.Model(&model.User{}).Where("id = ?", ids[0]).Update("name", otherID[:len(otherID)-1]).Error; err != nil {
		t.Fatal(err)
	}
	v, err := s.CreateTest(ctx, ids[0], team, team)
	if err != nil {
		t.Fatal(err)
	}
	if v.State.Players[0].ID != otherID {
		t.Fatalf("synthetic player ID = %q, want %q", v.State.Players[0].ID, otherID)
	}
	if _, err := s.Read(ctx, v.Match.ID, otherID); !errors.Is(err, ErrForbidden) {
		t.Fatalf("test read by another user: %v", err)
	}
	cmd := game.Command{ID: "forbidden", ExpectedRevision: v.State.Revision}
	if _, err := s.Apply(ctx, v.Match.ID, otherID, "SURRENDER", cmd); !errors.Is(err, ErrForbidden) {
		t.Fatalf("test surrender by another user: %v", err)
	}
	if err := s.Tick(ctx, v.State.TurnDeadline.Add(time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	finished, err := s.Read(ctx, v.Match.ID, ids[0])
	if err != nil {
		t.Fatal(err)
	}
	if !finished.Match.Finished || !finished.State.Finished || finished.State.WinnerID != "" || finished.State.LastEvent.Type != "TEST_FINISHED" {
		t.Fatalf("unexpected result after expiry: finished=%v winner=%q event=%s", finished.State.Finished, finished.State.WinnerID, finished.State.LastEvent.Type)
	}
}

func TestCreateTestUsesFallbackName(t *testing.T) {
	s, ids, _ := testStore(t)
	ctx := context.Background()
	team := []string{"sophie", "jude", "nadia"}
	if err := s.DB.Model(&model.User{}).Where("id = ?", ids[0]).Update("name", "").Error; err != nil {
		t.Fatal(err)
	}
	for _, owner := range []string{ids[0], uuid.NewString()} {
		v, err := s.CreateTest(ctx, owner, team, team)
		if err != nil {
			t.Fatal(err)
		}
		if v.State.Players[0].Name != "tester1" || v.State.Players[1].Name != "tester2" {
			t.Fatalf("fallback names: %v", v.State.Players)
		}
	}
}
