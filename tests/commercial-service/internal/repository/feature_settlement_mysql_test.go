package repository_test

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"testing"
	"time"

	_ "github.com/go-sql-driver/mysql"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"metarang/commercial-service/internal/handler"
	"metarang/commercial-service/internal/repository"
	"metarang/commercial-service/internal/service"
	pb "metarang/shared/pb/commercial"
	sharedauth "metarang/shared/pkg/auth"
)

func TestFeatureSettlementMySQL(t *testing.T) {
	dsn := os.Getenv("UNSEEN_EVENTS_TEST_DSN")
	if dsn == "" {
		t.Skip("set UNSEEN_EVENTS_TEST_DSN for MySQL settlement integration")
	}
	db, err := sql.Open("mysql", dsn)
	require.NoError(t, err)
	defer db.Close()

	ctx := context.Background()
	buyer := uint64(time.Now().UnixNano())
	seller := buyer + 1
	key := fmt.Sprintf("test-purchase:%d", buyer)
	_, err = db.ExecContext(ctx, "INSERT INTO wallets (user_id, psc, irr) VALUES (?, 100, 20), (?, 0, 0)", buyer, seller)
	require.NoError(t, err)
	defer func() {
		_, err := db.ExecContext(ctx, "DELETE FROM wallet_mutation_operations WHERE idempotency_key LIKE ?", key+":%")
		require.NoError(t, err)
		_, err = db.ExecContext(ctx, "DELETE FROM wallets WHERE user_id IN (?, ?)", buyer, seller)
		require.NoError(t, err)
	}()

	require.True(t, sharedauth.RequiresServiceAuth(pb.WalletService_SettleFeaturePurchase_FullMethodName))
	wallet := handler.NewWalletHandler(service.NewWalletService(repository.NewWalletRepository(db)))
	request := &pb.SettleFeaturePurchaseRequest{
		IdempotencyKey: key, BuyerId: buyer, SellerId: seller,
		BuyerPsc: 25, BuyerIrr: 30, SellerPsc: 23, SellerIrr: 28,
	}
	checkBalance := func(id uint64, wantPSC, wantIRR int64) {
		t.Helper()
		var psc, irr int64
		require.NoError(t, db.QueryRowContext(ctx, "SELECT CAST(psc AS SIGNED), irr FROM wallets WHERE user_id = ?", id).Scan(&psc, &irr))
		require.Equal(t, wantPSC, psc)
		require.Equal(t, wantIRR, irr)
	}
	_, err = wallet.SettleFeaturePurchase(ctx, request)
	require.Equal(t, codes.FailedPrecondition, status.Code(err))
	checkBalance(buyer, 100, 20)
	checkBalance(seller, 0, 0)

	_, err = db.ExecContext(ctx, "UPDATE wallets SET irr = 100 WHERE user_id = ?", buyer)
	require.NoError(t, err)
	results := make(chan error, 2)
	for range 2 {
		go func() {
			_, err := wallet.SettleFeaturePurchase(ctx, request)
			results <- err
		}()
	}
	require.NoError(t, <-results)
	require.NoError(t, <-results)
	checkBalance(buyer, 75, 70)
	checkBalance(seller, 23, 28)

	request.BuyerIrr = 35
	_, err = wallet.SettleFeaturePurchase(ctx, request)
	require.ErrorContains(t, err, "idempotency key conflicts")
	checkBalance(buyer, 75, 70)
	checkBalance(seller, 23, 28)
}
