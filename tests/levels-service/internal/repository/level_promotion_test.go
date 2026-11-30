package repository_test

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/require"

	"metarang/levels-service/internal/repository"
	pb "metarang/shared/pb/levels"
	"metarang/shared/pkg/unseenevents"
)

func TestPromoteLevelsQueuesEachTransitionBeforeAwardingPrizes(t *testing.T) {
	for _, tc := range []struct {
		name       string
		failInsert bool
	}{
		{name: "multi-level jump"},
		{name: "rollback when the second event insert fails", failInsert: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, mock, err := sqlmock.New()
			require.NoError(t, err)
			defer db.Close()
			mock.ExpectBegin()
			mock.ExpectQuery("FROM users WHERE id = .* FOR UPDATE").WithArgs(550, 7).
				WillReturnRows(sqlmock.NewRows([]string{"score"}).AddRow(550))
			mock.ExpectQuery("FROM level_user lu JOIN levels").WithArgs(7).
				WillReturnRows(sqlmock.NewRows([]string{"id", "name", "score"}).AddRow(3, "Level 3", 300))
			mock.ExpectQuery("FROM levels WHERE").WithArgs(300, 550).
				WillReturnRows(sqlmock.NewRows([]string{"id", "name", "threshold"}).
					AddRow(4, "Level 4", 400).AddRow(5, "Level 5", 500))
			for _, transition := range []struct {
				id      int
				payload string
			}{
				{4, `{"previous_level":{"id":3,"name":"Level 3"},"new_level":{"id":4,"name":"Level 4"},"reward":null}`},
				{5, `{"previous_level":{"id":4,"name":"Level 4"},"new_level":{"id":5,"name":"Level 5"},"reward":null}`},
			} {
				mock.ExpectExec("INSERT INTO level_user").WithArgs(7, transition.id).
					WillReturnResult(sqlmock.NewResult(1, 1))
				insert := mock.ExpectExec("INSERT INTO citizen_unseen_events").
					WithArgs(7, "level_up", transition.id, sqlmock.AnyArg(), transition.payload)
				if tc.failInsert && transition.id == 5 {
					insert.WillReturnError(errors.New("event storage unavailable"))
				} else {
					insert.WillReturnResult(sqlmock.NewResult(1, 1))
				}
			}
			if tc.failInsert {
				mock.ExpectRollback()
			} else {
				mock.ExpectQuery("FROM level_prizes").WithArgs(4).
					WillReturnRows(sqlmock.NewRows([]string{"id", "level_id", "psc", "blue", "red", "yellow", "effect", "satisfaction", "created_at"}).
						AddRow(9, 4, 100, 0, 0, 0, 0, 0, nil))
				mock.ExpectQuery("FROM recieved_level_prizes").WithArgs(7, 9).
					WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(0))
				mock.ExpectQuery("FROM system_variables").WithArgs("psc").
					WillReturnRows(sqlmock.NewRows([]string{"value"}).AddRow("80"))
				mock.ExpectExec("INSERT INTO recieved_level_prizes").WithArgs(7, 9).
					WillReturnResult(sqlmock.NewResult(1, 1))
				mock.ExpectExec("UPDATE citizen_unseen_events").WithArgs(`{"psc":"1.25"}`, 7, "level_up", 4).
					WillReturnResult(sqlmock.NewResult(0, 1))
				mock.ExpectQuery("FROM level_prizes").WithArgs(5).WillReturnError(sql.ErrNoRows)
				mock.ExpectCommit()
			}
			paid := 0
			id, err := repository.NewLevelRepository(db, "").PromoteLevels(context.Background(), 7, 550, func(_ context.Context, prize *pb.LevelPrize, rate float64) (unseenevents.Reward, error) {
				paid++
				require.Equal(t, uint64(9), prize.Id)
				require.Equal(t, float64(80), rate)
				return unseenevents.Reward{"psc": "1.25"}, nil
			})
			if tc.failInsert {
				require.ErrorContains(t, err, "event storage unavailable")
				require.Zero(t, id)
				require.Zero(t, paid)
			} else {
				require.NoError(t, err)
				require.Equal(t, uint64(5), id)
				require.Equal(t, 1, paid)
			}
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}
