// Package client provides gRPC clients for external services used by the levels service.
package client

import (
	"context"
	"fmt"
	"time"

	pb "metarang/shared/pb/commercial"
	grpcutil "metarang/shared/pkg/grpc"

	"google.golang.org/grpc"
)

// CommercialClient defines wallet operations needed by levels service.
type CommercialClient interface {
	AddBalance(ctx context.Context, userID uint64, asset string, amount float64) error
	Close() error
}

type commercialClient struct {
	walletClient pb.WalletServiceClient
	conn         *grpc.ClientConn
}

// NewCommercialClient creates a gRPC client to commercial-service.
func NewCommercialClient(address string) (CommercialClient, error) {
	conn, err := grpcutil.DialContextWithTimeout(address, 5*time.Second)
	if err != nil {
		return nil, fmt.Errorf("failed to connect to commercial service at %s: %w", address, err)
	}

	return &commercialClient{
		walletClient: pb.NewWalletServiceClient(conn),
		conn:         conn,
	}, nil
}

func (c *commercialClient) Close() error {
	if c.conn == nil {
		return nil
	}
	return c.conn.Close()
}

func (c *commercialClient) AddBalance(ctx context.Context, userID uint64, asset string, amount float64) error {
	return c.AddBalanceWithIdempotencyKey(ctx, userID, asset, amount, "")
}

func (c *commercialClient) AddBalanceWithIdempotencyKey(ctx context.Context, userID uint64, asset string, amount float64, key string) error {
	req := &pb.AddBalanceRequest{
		UserId:         userID,
		Asset:          asset,
		Amount:         amount,
		IdempotencyKey: key,
	}

	resp, err := c.walletClient.AddBalance(ctx, req)
	if err != nil {
		return fmt.Errorf("failed to add %s balance: %w", asset, err)
	}
	if !resp.Success {
		return fmt.Errorf("commercial add balance failed: %s", resp.Message)
	}

	return nil
}
