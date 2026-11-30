package service_test

import (
	"context"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"

	"metarang/dynasty-service/internal/service"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"metarang/dynasty-service/internal/models"
	"metarang/dynasty-service/internal/repository"
	"metarang/dynasty-service/internal/validation"
)

func TestJoinRequestService_SendJoinRequest(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()

	joinRequestRepo := repository.NewJoinRequestRepository(db)
	dynastyRepo := repository.NewDynastyRepository(db)
	familyRepo := repository.NewFamilyRepository(db)
	prizeRepo := repository.NewPrizeRepository(db)
	service := service.NewJoinRequestService(joinRequestRepo, dynastyRepo, familyRepo, prizeRepo, validation.NewFamilyValidator(repository.NewValidationRepository(db)), nil, "localhost:50054")

	ctx := context.Background()
	fromUserID := uint64(1)
	toUserID := uint64(2)
	relationship := "offspring"

	t.Run("Success", func(t *testing.T) {
		expectSendJoinRequestRules(mock, fromUserID, toUserID, relationship)
		mock.ExpectQuery("SELECT TIMESTAMPDIFF").
			WithArgs(toUserID).
			WillReturnRows(sqlmock.NewRows([]string{"is_under_18"}).AddRow(true))

		template := "[sender-name] ([sender-code]) requested [relationship] with [reciever-name]"
		mock.ExpectQuery("SELECT message FROM dynasty_messages").
			WithArgs("reciever_message").
			WillReturnRows(sqlmock.NewRows([]string{"message"}).AddRow(template))
		expectUserBasicInfo(mock, fromUserID, "S1", "Sender")
		expectUserBasicInfo(mock, toUserID, "R2", "Receiver")

		mock.ExpectExec("INSERT INTO join_requests").
			WithArgs(fromUserID, toUserID, 0, relationship, sqlmock.AnyArg()).
			WillReturnResult(sqlmock.NewResult(1, 1))

		// Create child permissions
		mock.ExpectExec("INSERT INTO children_permissions").
			WithArgs(sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg()).
			WillReturnResult(sqlmock.NewResult(1, 1))

		permissions := &models.ChildPermission{
			BFR: true,
			SF:  false,
			W:   true,
		}

		req, err := service.SendJoinRequest(ctx, fromUserID, toUserID, relationship, nil, permissions)
		require.NoError(t, err)
		assert.NotNil(t, req)
		assert.Equal(t, fromUserID, req.FromUser)
		assert.Equal(t, toUserID, req.ToUser)
		assert.Equal(t, relationship, req.Relationship)
		require.NotNil(t, req.Message)
		assert.Equal(t, "Sender (S1) requested فرزند with Receiver", *req.Message)
	})

	require.NoError(t, mock.ExpectationsWereMet())
}

func TestJoinRequestService_AcceptJoinRequest(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()

	joinRequestRepo := repository.NewJoinRequestRepository(db)
	dynastyRepo := repository.NewDynastyRepository(db)
	familyRepo := repository.NewFamilyRepository(db)
	prizeRepo := repository.NewPrizeRepository(db)
	service := service.NewJoinRequestService(joinRequestRepo, dynastyRepo, familyRepo, prizeRepo, validation.NewFamilyValidator(repository.NewValidationRepository(db)), nil, "localhost:50054")

	ctx := context.Background()
	requestID := uint64(1)
	fromUserID := uint64(1)
	toUserID := uint64(2)

	t.Run("Success", func(t *testing.T) {
		// Get join request
		mock.ExpectQuery("SELECT id, from_user, to_user").
			WithArgs(requestID).
			WillReturnRows(sqlmock.NewRows([]string{"id", "from_user", "to_user", "status", "relationship", "message", "created_at", "updated_at"}).
				AddRow(requestID, fromUserID, toUserID, 0, "offspring", "Test", time.Now(), time.Now()))

		// Update status

		// Get dynasty
		mock.ExpectQuery("SELECT id, user_id, feature_id").
			WithArgs(fromUserID).
			WillReturnRows(sqlmock.NewRows([]string{"id", "user_id", "feature_id", "created_at", "updated_at"}).
				AddRow(1, fromUserID, 100, time.Now(), time.Now()))

		// Get family
		mock.ExpectQuery("SELECT id, dynasty_id").
			WithArgs(1).
			WillReturnRows(sqlmock.NewRows([]string{"id", "dynasty_id", "created_at", "updated_at"}).
				AddRow(1, 1, time.Now(), time.Now()))

		// Load the prize before committing the membership and unseen event.
		now := time.Now()
		mock.ExpectQuery("FROM dynasty_prizes").
			WithArgs("offspring").
			WillReturnRows(sqlmock.NewRows([]string{"id", "member", "satisfaction", "introduction_profit_increase", "accumulated_capital_reserve", "data_storage", "psc", "created_at", "updated_at"}).
				AddRow(8, "offspring", 0.1, 0.2, 0.3, 0.4, 1000, now, now))
		mock.ExpectQuery("SELECT message FROM dynasty_messages").
			WithArgs("requester_accept_message").
			WillReturnRows(sqlmock.NewRows([]string{"message"}).AddRow(""))
		mock.ExpectBegin()
		mock.ExpectExec("UPDATE join_requests SET status").
			WithArgs(requestID, toUserID).
			WillReturnResult(sqlmock.NewResult(0, 1))
		mock.ExpectQuery("SELECT inviter.name, invitee.code, invitee.name").
			WithArgs(toUserID, fromUserID).
			WillReturnRows(sqlmock.NewRows([]string{"name", "code", "name"}).AddRow("Inviter", "C2", "Invitee"))
		mock.ExpectExec("INSERT INTO family_members").
			WithArgs(sqlmock.AnyArg(), toUserID, "offspring").
			WillReturnResult(sqlmock.NewResult(1, 1))
		mock.ExpectExec("SAVEPOINT dynasty_prize").WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectExec("INSERT INTO received_prizes").
			WithArgs(fromUserID, uint64(8), sqlmock.AnyArg()).
			WillReturnResult(sqlmock.NewResult(1, 1))
		mock.ExpectExec("INSERT INTO citizen_unseen_events").
			WithArgs(fromUserID, "dynasty_member_joined", requestID, sqlmock.AnyArg(), sqlmock.AnyArg()).
			WillReturnResult(sqlmock.NewResult(1, 1))
		mock.ExpectCommit()

		// Check user ages
		mock.ExpectQuery("SELECT TIMESTAMPDIFF").
			WithArgs(fromUserID).
			WillReturnRows(sqlmock.NewRows([]string{"is_under_18"}).AddRow(false))
		mock.ExpectQuery("SELECT TIMESTAMPDIFF").
			WithArgs(toUserID).
			WillReturnRows(sqlmock.NewRows([]string{"is_under_18"}).AddRow(true))

		// Get existing permissions
		mock.ExpectQuery("SELECT id, user_id").
			WithArgs(toUserID).
			WillReturnRows(sqlmock.NewRows([]string{"id", "user_id", "verified", "BFR", "SF", "W", "JU", "DM", "PIUP", "PITC", "PIC", "ESOO", "COTB", "created_at", "updated_at"}).
				AddRow(1, toUserID, false, true, false, true, false, false, false, false, false, false, false, time.Now(), time.Now()))

		// Update permissions
		mock.ExpectExec("UPDATE children_permissions").
			WithArgs(sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), toUserID).
			WillReturnResult(sqlmock.NewResult(0, 1))

		err := service.AcceptJoinRequest(ctx, requestID, toUserID)
		require.NoError(t, err)
	})

	require.NoError(t, mock.ExpectationsWereMet())
}

func TestJoinRequestService_RejectJoinRequest(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()

	joinRequestRepo := repository.NewJoinRequestRepository(db)
	dynastyRepo := repository.NewDynastyRepository(db)
	familyRepo := repository.NewFamilyRepository(db)
	prizeRepo := repository.NewPrizeRepository(db)
	service := service.NewJoinRequestService(joinRequestRepo, dynastyRepo, familyRepo, prizeRepo, validation.NewFamilyValidator(repository.NewValidationRepository(db)), nil, "localhost:50054")

	ctx := context.Background()
	requestID := uint64(1)
	fromUserID := uint64(1)
	toUserID := uint64(2)

	t.Run("Success", func(t *testing.T) {
		// Get join request
		mock.ExpectQuery("SELECT id, from_user, to_user").
			WithArgs(requestID).
			WillReturnRows(sqlmock.NewRows([]string{"id", "from_user", "to_user", "status", "relationship", "message", "created_at", "updated_at"}).
				AddRow(requestID, fromUserID, toUserID, 0, "offspring", "Test", time.Now(), time.Now()))

		// Update status to rejected (-1 per API spec)
		mock.ExpectExec("UPDATE join_requests SET status").
			WithArgs(-1, requestID).
			WillReturnResult(sqlmock.NewResult(0, 1))

		err := service.RejectJoinRequest(ctx, requestID, toUserID)
		require.NoError(t, err)
	})

	require.NoError(t, mock.ExpectationsWereMet())
}

func TestJoinRequestService_DeleteJoinRequest(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()

	joinRequestRepo := repository.NewJoinRequestRepository(db)
	dynastyRepo := repository.NewDynastyRepository(db)
	familyRepo := repository.NewFamilyRepository(db)
	prizeRepo := repository.NewPrizeRepository(db)
	service := service.NewJoinRequestService(joinRequestRepo, dynastyRepo, familyRepo, prizeRepo, validation.NewFamilyValidator(repository.NewValidationRepository(db)), nil, "localhost:50054")

	ctx := context.Background()
	requestID := uint64(1)
	fromUserID := uint64(1)

	t.Run("Success", func(t *testing.T) {
		// Get join request
		mock.ExpectQuery("SELECT id, from_user, to_user").
			WithArgs(requestID).
			WillReturnRows(sqlmock.NewRows([]string{"id", "from_user", "to_user", "status", "relationship", "message", "created_at", "updated_at"}).
				AddRow(requestID, fromUserID, 2, 0, "offspring", "Test", time.Now(), time.Now()))

		// Delete request
		mock.ExpectExec("DELETE FROM join_requests").
			WithArgs(requestID).
			WillReturnResult(sqlmock.NewResult(0, 1))

		err := service.DeleteJoinRequest(ctx, requestID, fromUserID)
		require.NoError(t, err)
	})

	require.NoError(t, mock.ExpectationsWereMet())
}
