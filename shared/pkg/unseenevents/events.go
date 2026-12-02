// Package unseenevents defines the shared persistence contract for citizen events.
package unseenevents

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

type Type string

const (
	LevelUp             Type = "level_up"
	FeatureSold         Type = "feature_sold"
	BuyRequestAccepted  Type = "buy_request_accepted"
	DynastyMemberJoined Type = "dynasty_member_joined"
)

type Level struct {
	ID   uint64 `json:"id"`
	Name string `json:"name"`
}

type Citizen struct {
	Code string `json:"code"`
	Name string `json:"name"`
}

// Reward contains confirmed reward amounts keyed by asset or reward attribute.
type Reward map[string]string

type Promotion struct {
	PreviousLevel *Level `json:"previous_level"`
	NewLevel      Level  `json:"new_level"`
	Reward        Reward `json:"reward"`
}

type Trade struct {
	FeatureID   uint64 `json:"feature_id"`
	FeatureCode string `json:"feature_code"`
	PricePSC    string `json:"price_psc"`
	PriceIRR    string `json:"price_irr"`
}

type Sale struct {
	Trade
	Buyer Citizen `json:"buyer"`
}

type AcceptedRequest struct {
	Trade
	BuyRequestID uint64  `json:"buy_request_id"`
	Seller       Citizen `json:"seller"`
}

type DynastyMembership struct {
	DynastyID    uint64  `json:"dynasty_id"`
	DynastyName  string  `json:"dynasty_name"`
	Member       Citizen `json:"member"`
	Relationship string  `json:"relationship"`
	Reward       Reward  `json:"reward"`
}

type Record struct {
	ID         uint64
	Type       Type
	OccurredAt time.Time
	Payload    json.RawMessage
}

// Insert uses the producer's transaction to publish an event at commit.
func Insert(ctx context.Context, tx *sql.Tx, userID uint64, eventType Type, sourceID uint64, occurredAt time.Time, payload any) error {
	data, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	// Format the UTC wall time explicitly. The MySQL session can use the project time zone.
	_, err = tx.ExecContext(ctx, `
		INSERT INTO citizen_unseen_events (user_id, event_type, source_id, occurred_at, payload)
		VALUES (?, ?, ?, ?, ?)
		ON DUPLICATE KEY UPDATE id = id`,
		userID, eventType, sourceID, occurredAt.UTC().Format("2006-01-02 15:04:05.000000"), string(data))
	return err
}

func ConfirmPromotionReward(ctx context.Context, tx *sql.Tx, userID, levelID uint64, reward Reward) error {
	data, err := json.Marshal(reward)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `
		UPDATE citizen_unseen_events SET payload = JSON_SET(payload, '$.reward', CAST(? AS JSON))
		WHERE user_id = ? AND event_type = ? AND source_id = ? AND seen_at IS NULL`, string(data), userID, LevelUp, levelID)
	return err
}

type Store struct {
	db *sql.DB
}

func NewStore(db *sql.DB) *Store { return &Store{db: db} }

func (s *Store) Count(ctx context.Context, userID uint64) (int64, error) {
	var count int64
	err := s.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM citizen_unseen_events WHERE user_id = ? AND seen_at IS NULL`, userID).Scan(&count)
	return count, err
}

func (s *Store) List(ctx context.Context, userID uint64) ([]Record, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, event_type, CAST(occurred_at AS CHAR), payload
		FROM citizen_unseen_events WHERE user_id = ? AND seen_at IS NULL
		ORDER BY occurred_at, id`, userID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	records := make([]Record, 0)
	for rows.Next() {
		record, err := scanRecord(rows)
		if err != nil {
			return nil, err
		}
		records = append(records, record)
	}
	return records, rows.Err()
}

func (s *Store) Find(ctx context.Context, userID, eventID uint64) (Record, error) {
	return scanRecord(s.db.QueryRowContext(ctx, `
		SELECT id, event_type, CAST(occurred_at AS CHAR), payload
		FROM citizen_unseen_events WHERE user_id = ? AND id = ? AND seen_at IS NULL`, userID, eventID))
}

func (s *Store) MarkSeen(ctx context.Context, userID, eventID uint64) error {
	result, err := s.db.ExecContext(ctx, `
		UPDATE citizen_unseen_events SET seen_at = UTC_TIMESTAMP(6)
		WHERE user_id = ? AND id = ? AND seen_at IS NULL`, userID, eventID)
	if err != nil {
		return err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if affected == 0 {
		return sql.ErrNoRows
	}
	if affected != 1 {
		return errors.New("unexpected number of updated unseen events")
	}
	return nil
}

func scanRecord(row interface{ Scan(...any) error }) (Record, error) {
	var record Record
	var occurredAt string
	if err := row.Scan(&record.ID, &record.Type, &occurredAt, &record.Payload); err != nil {
		return Record{}, err
	}
	var err error
	record.OccurredAt, err = time.Parse("2006-01-02 15:04:05", occurredAt)
	return record, err
}
