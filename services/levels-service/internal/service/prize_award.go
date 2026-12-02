package service

import (
	"context"
	"fmt"
	"math"
	"strconv"

	"github.com/shopspring/decimal"

	"metarang/levels-service/internal/client"
	pb "metarang/shared/pb/levels"
	"metarang/shared/pkg/unseenevents"
)

func applyLevelPrizeBalances(
	ctx context.Context,
	commercialClient client.CommercialClient,
	userID uint64,
	prize *pb.LevelPrize,
	pscRate float64,
) error {
	_, err := awardLevelPrize(ctx, commercialClient, userID, prize, pscRate)
	return err
}

func awardLevelPrize(
	ctx context.Context,
	commercialClient client.CommercialClient,
	userID uint64,
	prize *pb.LevelPrize,
	pscRate float64,
) (unseenevents.Reward, error) {
	if pscRate <= 0 || math.IsNaN(pscRate) || math.IsInf(pscRate, 0) {
		return nil, fmt.Errorf("invalid psc rate: %.4f", pscRate)
	}
	values := []struct{ asset, value string }{
		{"psc", prize.Psc}, {"blue", prize.Blue}, {"red", prize.Red}, {"yellow", prize.Yellow},
		{"effect", strconv.FormatInt(prize.Effect, 10)}, {"satisfaction", prize.Satisfaction},
	}
	amounts := make([]float64, len(values))
	reward := make(unseenevents.Reward, len(values))
	// Validate all assets before making the first wallet call.
	for i, entry := range values {
		amount, err := strconv.ParseFloat(entry.value, 64)
		if err != nil {
			return nil, fmt.Errorf("failed to parse numeric value %q: %w", entry.value, err)
		}
		if entry.asset == "psc" {
			amount /= pscRate
		}
		if math.IsNaN(amount) || math.IsInf(amount, 0) || amount < 0 {
			return nil, fmt.Errorf("invalid %s reward amount", entry.asset)
		}
		rounded := decimal.NewFromFloat(amount).Round(2)
		amounts[i], _ = rounded.Float64()
		reward[entry.asset] = rounded.String()
	}
	addBalance := commercialClient.AddBalance
	if keyed, ok := commercialClient.(interface {
		AddBalanceWithIdempotencyKey(context.Context, uint64, string, float64, string) error
	}); ok {
		addBalance = func(ctx context.Context, userID uint64, asset string, amount float64) error {
			return keyed.AddBalanceWithIdempotencyKey(ctx, userID, asset, amount,
				fmt.Sprintf("level-prize:%d:%d:%s", userID, prize.Id, asset))
		}
	}
	for i, entry := range values {
		if amounts[i] != 0 {
			if err := addBalance(ctx, userID, entry.asset, amounts[i]); err != nil {
				return nil, err
			}
		}
	}
	return reward, nil
}
