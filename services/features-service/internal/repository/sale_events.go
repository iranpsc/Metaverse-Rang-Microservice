package repository

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"metarang/features-service/internal/models"
	"metarang/shared/pkg/unseenevents"
)

// VerifySaleOwner locks the feature against another sale until the caller commits.
func (r *FeatureRepository) VerifySaleOwner(ctx context.Context, tx *sql.Tx, featureID, sellerID uint64) error {
	var ownerID uint64
	err := tx.QueryRowContext(ctx, "SELECT owner_id FROM features WHERE id = ? FOR UPDATE", featureID).Scan(&ownerID)
	if err != nil {
		return err
	}
	if ownerID != sellerID {
		return fmt.Errorf("unauthorized: not the seller")
	}
	return nil
}

func (r *PropertiesRepository) VerifySaleListing(ctx context.Context, tx *sql.Tx, listing *models.FeatureProperties) error {
	var id string
	err := tx.QueryRowContext(ctx, `
		SELECT id FROM feature_properties
		WHERE id = ? AND rgb = ? AND price_psc = ? AND price_irr = ? FOR UPDATE`,
		listing.ID, listing.RGB, listing.PricePSC, listing.PriceIRR).Scan(&id)
	if err == sql.ErrNoRows {
		return fmt.Errorf("feature listing changed during purchase")
	}
	return err
}

func (r *BuyRequestRepository) LockPendingRequestPrices(ctx context.Context, tx *sql.Tx, requestID uint64) (psc, irr string, err error) {
	var status int
	err = tx.QueryRowContext(ctx, `
		SELECT status, price_psc, price_irr FROM buy_feature_requests
		WHERE id = ? AND deleted_at IS NULL FOR UPDATE`, requestID).Scan(&status, &psc, &irr)
	if err == sql.ErrNoRows || (err == nil && status != 0) {
		return "", "", fmt.Errorf("buy request is not pending")
	}
	return psc, irr, err
}

// RecordSaleEvents publishes the seller's sale and, for an accepted request,
// the buyer's acceptance in the transaction that transfers ownership.
func (r *TradeRepository) RecordSaleEvents(
	ctx context.Context, tx *sql.Tx, tradeID, requestID, buyerID, sellerID uint64,
	trade unseenevents.Trade,
) error {
	if buyerID == sellerID {
		return nil
	}
	buyer, err := saleCitizen(ctx, tx, buyerID)
	if err != nil {
		return err
	}
	occurredAt := time.Now()
	if err := unseenevents.Insert(ctx, tx, sellerID, unseenevents.FeatureSold, tradeID, occurredAt, unseenevents.Sale{
		Trade: trade, Buyer: buyer,
	}); err != nil {
		return err
	}
	if requestID == 0 {
		return nil
	}
	seller, err := saleCitizen(ctx, tx, sellerID)
	if err != nil {
		return err
	}
	return unseenevents.Insert(ctx, tx, buyerID, unseenevents.BuyRequestAccepted, requestID, occurredAt, unseenevents.AcceptedRequest{
		Trade: trade, BuyRequestID: requestID, Seller: seller,
	})
}

func saleCitizen(ctx context.Context, tx *sql.Tx, id uint64) (unseenevents.Citizen, error) {
	var citizen unseenevents.Citizen
	err := tx.QueryRowContext(ctx, "SELECT code, name FROM users WHERE id = ?", id).Scan(&citizen.Code, &citizen.Name)
	if err != nil {
		return citizen, fmt.Errorf("failed to get trade participant: %w", err)
	}
	return citizen, nil
}
