package unseenevents

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"testing"
	"time"

	_ "github.com/go-sql-driver/mysql"
)

func TestMySQLQueue(t *testing.T) {
	dsn := os.Getenv("UNSEEN_EVENTS_TEST_DSN")
	if dsn == "" {
		t.Skip("set UNSEEN_EVENTS_TEST_DSN to an isolated MySQL database with the unseen events migration applied")
	}
	db, err := sql.Open("mysql", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	store := NewStore(db)
	userID := uint64(time.Now().UnixNano())
	t.Cleanup(func() {
		if _, err := db.Exec("DELETE FROM citizen_unseen_events WHERE user_id = ?", userID); err != nil {
			t.Error(err)
		}
	})

	checkCount := func(want int64) {
		t.Helper()
		if count, err := store.Count(ctx, userID); err != nil || count != want {
			t.Fatalf("queue count = %d, %v, want %d", count, err, want)
		}
	}
	checkCount(0)
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	instant := time.Date(2024, 3, 20, 1, 30, 1, 123456000, time.FixedZone("Tehran", 12600))
	promotion := Promotion{NewLevel: Level{ID: 4, Name: "سطح چهار"}}
	for _, id := range []uint64{4, 5, 5} {
		promotion.NewLevel.ID = id
		if err := Insert(ctx, tx, userID, LevelUp, id, instant, promotion); err != nil {
			t.Fatal(err)
		}
	}
	if err := ConfirmPromotionReward(ctx, tx, userID, 4, Reward{"psc": "1.25"}); err != nil {
		t.Fatal(err)
	}
	checkCount(0)
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	checkCount(2)
	list, err := store.List(ctx, userID)
	if err != nil || len(list) != 2 || list[0].ID >= list[1].ID {
		t.Fatalf("FIFO list = %+v, %v", list, err)
	}
	if !list[0].OccurredAt.Equal(instant) {
		t.Fatalf("timestamp = %v, want %v", list[0].OccurredAt, instant)
	}
	if _, err := store.Find(ctx, userID+1, list[0].ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("foreign read = %v", err)
	}
	results := make(chan error, 2)
	for range 2 {
		go func() { results <- store.MarkSeen(ctx, userID, list[0].ID) }()
	}
	first, second := <-results, <-results
	firstWon := first == nil && errors.Is(second, sql.ErrNoRows)
	secondWon := second == nil && errors.Is(first, sql.ErrNoRows)
	if !firstWon && !secondWon {
		t.Fatalf("concurrent consume returned %v, %v", first, second)
	}
	checkCount(1)
	remaining, err := store.List(ctx, userID)
	if err != nil || len(remaining) != 1 || remaining[0].ID != list[1].ID {
		t.Fatalf("remaining queue = %+v, %v", remaining, err)
	}
	if err := store.MarkSeen(ctx, userID, list[1].ID); err != nil {
		t.Fatal(err)
	}
	checkCount(0)
}
