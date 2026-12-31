package grpcv2

import (
	"context"
	"os"
	"testing"
	"time"

	"auxilia/domain/model"
	pb "auxilia/pb/v2"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

func TestCreateTestGameRequiresEnabledEnvironment(t *testing.T) {
	f := transport(t)
	const env = "AUXILIA_ENABLE_TEST_MODE"
	t.Setenv(env, "false")
	request := &pb.TestGameRequest{
		LeftDefinitionIds:  []string{"sophie", "jude", "nadia"},
		RightDefinitionIds: []string{"tsukiha", "aoi", "sena"},
	}
	if _, err := f.client.CreateTestGame(f.contexts[0], request); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("CreateTestGame with flag false: %v", err)
	}
	if err := os.Unsetenv(env); err != nil {
		t.Fatal(err)
	}
	if _, err := f.client.CreateTestGame(f.contexts[0], request); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("CreateTestGame with flag unset: %v", err)
	}
	t.Setenv(env, "true")
	if _, err := f.client.CreateTestGame(context.Background(), request); status.Code(err) != codes.Unauthenticated {
		t.Fatalf("CreateTestGame without a session: %v", err)
	}
}

func TestCreateTestGameLetsOwnerPlayBothSides(t *testing.T) {
	t.Setenv("AUXILIA_ENABLE_TEST_MODE", "true")
	f := transport(t)
	owner, other := f.contexts[0], f.contexts[1]
	request := &pb.TestGameRequest{
		LeftDefinitionIds:  []string{"sophie", "jude", "nadia"},
		RightDefinitionIds: []string{"tsukiha", "aoi", "sena"},
	}
	v, err := f.client.CreateTestGame(owner, request)
	if err != nil {
		t.Fatal(err)
	}
	if v.RoomId != 0 || v.State.TestOwnerId != f.ids[0] || !v.State.Started || v.State.Finished || v.LastLogSequence != 1 {
		t.Fatalf("unexpected initial test snapshot: %v", v)
	}
	if len(v.State.Players) != 2 || len(v.State.Characters) != 6 {
		t.Fatalf("unexpected roster: %v", v.State)
	}
	for side, picks := range [2][]string{request.LeftDefinitionIds, request.RightDefinitionIds} {
		for i, pick := range picks {
			c := v.State.Characters[3*side+i]
			if c.DefinitionId != pick || c.OwnerId != v.State.Players[side].Id {
				t.Fatalf("side %d pick %d = %v, want %s", side, i, c, pick)
			}
		}
	}
	match := &pb.GameRequest{MatchId: v.State.MatchId}
	if _, err := f.client.GetGameData(other, match); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("GetGameData by another user: %v", err)
	}
	if _, err := f.client.ApplyMove(other, &pb.ActionRequest{
		MatchId: match.MatchId, CommandId: "forbidden", ExpectedRevision: v.State.Revision,
		CharacterId: "p1-c2", Target: &pb.Position{X: 2, Y: 2},
	}); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("ApplyMove by another user: %v", err)
	}

	plans := [2]struct {
		character            int
		move, target, facing *pb.Position
	}{
		// Jude heals himself, and Tsukiha places caltrops. Both skills work from their new positions.
		{1, &pb.Position{X: 2, Y: 2}, &pb.Position{X: 2, Y: 2}, &pb.Position{X: 1}},
		{3, &pb.Position{X: 6, Y: 4}, &pb.Position{X: 5, Y: 4}, &pb.Position{X: -1}},
	}
	command := func(id string) *pb.ActionRequest {
		return &pb.ActionRequest{MatchId: match.MatchId, CommandId: id, ExpectedRevision: v.State.Revision}
	}
	for range 2 {
		actor := v.State.TurnPlayerId
		side := 0
		if actor == v.State.Players[1].Id {
			side = 1
		}
		plan := plans[side]
		characterID := v.State.Characters[plan.character].Id
		move := command("move-" + characterID)
		move.CharacterId, move.Target = characterID, plan.move
		v, err = f.client.ApplyMove(owner, move)
		if err != nil {
			t.Fatalf("move for %s: %v", actor, err)
		}
		if !proto.Equal(v.State.Characters[plan.character].Position, plan.move) {
			t.Fatalf("move did not update %s's position", characterID)
		}

		attack := command("attack-" + characterID)
		attack.CharacterId, attack.AttackIndex = characterID, 2
		attack.Target, attack.Direction = plan.target, plan.facing
		v, err = f.client.ApplyAttack(owner, attack)
		if err != nil {
			t.Fatalf("attack for %s: %v", actor, err)
		}
		batch := lastPresentation(t, v)
		if len(batch.Events) == 0 || batch.Events[0].Type != "SKILL_USED" || batch.Events[0].SourcePlayerId != actor || batch.Events[0].SourceCharacterId != characterID {
			t.Fatalf("attack attribution for %s: %v", actor, batch)
		}

		v, err = f.client.EndTurn(owner, command("end-"+characterID))
		if err != nil {
			t.Fatalf("end turn for %s: %v", actor, err)
		}
		if v.State.Phase != "turn_end" {
			t.Fatalf("end turn left phase %q", v.State.Phase)
		}
		deadline, err := time.Parse(time.RFC3339Nano, v.State.PhaseDeadline)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.store.Tick(owner, deadline); err != nil {
			t.Fatal(err)
		}
		v, err = f.client.GetGameData(owner, match)
		if err != nil {
			t.Fatal(err)
		}
		if v.State.TurnPlayerId != v.State.Players[1-side].Id || v.State.Phase != "action" {
			t.Fatalf("turn did not switch after %s's turn", actor)
		}
	}

	v, err = f.client.Surrender(owner, command("finish"))
	if err != nil {
		t.Fatal(err)
	}
	if !v.State.Finished || v.State.WinnerId != "" || v.State.LastEvent.Type != "TEST_FINISHED" || v.P1RateDelta != 0 || v.P2RateDelta != 0 {
		t.Fatalf("unexpected test result: %v", v)
	}
	for _, id := range f.ids {
		var user model.User
		if err := f.store.DB.First(&user, "id = ?", id).Error; err != nil {
			t.Fatal(err)
		}
		if user.Rate != 1500 || user.NumBattles != 0 || user.NumWins != 0 {
			t.Fatalf("test changed user %s stats: rate=%d battles=%d wins=%d", id, user.Rate, user.NumBattles, user.NumWins)
		}
	}
}
