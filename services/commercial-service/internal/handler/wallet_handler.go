package handler

import (
	"context"
	"errors"
	"strconv"

	"github.com/go-sql-driver/mysql"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/emptypb"

	"metarang/commercial-service/internal/repository"
	"metarang/commercial-service/internal/service"
	pb "metarang/shared/pb/commercial"
)

type WalletHandler struct {
	pb.UnimplementedWalletServiceServer
	walletService service.WalletService
}

type idempotentWalletService interface {
	MutateBalanceIdempotently(context.Context, uint64, string, float64, string, string) (map[string]string, bool, error)
}

func (h *WalletHandler) SettleFeaturePurchase(ctx context.Context, req *pb.SettleFeaturePurchaseRequest) (*emptypb.Empty, error) {
	if req.GetBuyerId() == 0 || req.GetSellerId() == 0 || req.GetBuyerId() == req.GetSellerId() ||
		len(req.GetIdempotencyKey()) == 0 || len(req.GetIdempotencyKey()) > 100 {
		return nil, status.Error(codes.InvalidArgument, "invalid feature settlement")
	}
	wallet, ok := h.walletService.(interface {
		SettleFeaturePurchase(context.Context, *pb.SettleFeaturePurchaseRequest) error
	})
	if !ok {
		return nil, status.Error(codes.Unavailable, "wallet settlement unavailable")
	}
	err := wallet.SettleFeaturePurchase(ctx, req)
	if err == nil {
		return &emptypb.Empty{}, nil
	}
	if errors.Is(err, repository.ErrInsufficientWalletBalance) {
		return nil, status.Error(codes.FailedPrecondition, "insufficient balance")
	}
	var dbErr *mysql.MySQLError
	if errors.As(err, &dbErr) && (dbErr.Number == 1205 || dbErr.Number == 1213) {
		return nil, status.Error(codes.Unavailable, "wallet settlement temporarily unavailable")
	}
	return nil, status.Errorf(codes.Internal, "wallet settlement failed: %v", err)
}

func NewWalletHandler(walletService service.WalletService) *WalletHandler {
	return &WalletHandler{
		walletService: walletService,
	}
}

func RegisterWalletHandler(grpcServer *grpc.Server, walletService service.WalletService) {
	handler := NewWalletHandler(walletService)
	pb.RegisterWalletServiceServer(grpcServer, handler)
}

func (h *WalletHandler) GetWallet(ctx context.Context, req *pb.GetWalletRequest) (*pb.WalletResponse, error) {
	wallet, err := h.walletService.GetWallet(ctx, req.UserId)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "failed to get wallet: %v", err)
	}

	return toWalletResponse(wallet), nil
}

func (h *WalletHandler) CreateWallet(ctx context.Context, req *pb.CreateWalletRequest) (*pb.WalletResponse, error) {
	if req == nil || req.UserId == 0 {
		return nil, status.Error(codes.InvalidArgument, "user_id is required")
	}

	wallet, err := h.walletService.CreateWallet(ctx, req.UserId)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "failed to create wallet: %v", err)
	}

	return toWalletResponse(wallet), nil
}

func toWalletResponse(wallet map[string]string) *pb.WalletResponse {
	effect := 0.0
	if effectStr, ok := wallet["effect"]; ok && effectStr != "" {
		if parsedEffect, err := strconv.ParseFloat(effectStr, 64); err == nil {
			effect = parsedEffect
		}
	}

	return &pb.WalletResponse{
		Psc:          wallet["psc"],
		Irr:          wallet["irr"],
		Red:          wallet["red"],
		Blue:         wallet["blue"],
		Yellow:       wallet["yellow"],
		Satisfaction: wallet["satisfaction"],
		Effect:       effect,
	}
}

func (h *WalletHandler) DeductBalance(ctx context.Context, req *pb.DeductBalanceRequest) (*pb.DeductBalanceResponse, error) {
	var wallet map[string]string
	var err error
	if req.GetIdempotencyKey() != "" {
		service, ok := h.walletService.(idempotentWalletService)
		if !ok {
			err = status.Error(codes.Unavailable, "wallet idempotency is unavailable")
		} else {
			wallet, _, err = service.MutateBalanceIdempotently(ctx, req.UserId, req.Asset, req.Amount, "debit", req.GetIdempotencyKey())
		}
	} else {
		wallet, err = h.walletService.DeductBalance(ctx, req.UserId, req.Asset, req.Amount)
	}
	if err != nil {
		return &pb.DeductBalanceResponse{
			Success: false,
			Message: err.Error(),
		}, nil
	}

	return &pb.DeductBalanceResponse{
		Success: true,
		Message: "Balance deducted successfully",
		Wallet:  toWalletResponse(wallet),
	}, nil
}

func (h *WalletHandler) AddBalance(ctx context.Context, req *pb.AddBalanceRequest) (*pb.AddBalanceResponse, error) {
	var wallet map[string]string
	var err error
	if req.GetIdempotencyKey() != "" {
		service, ok := h.walletService.(idempotentWalletService)
		if !ok {
			err = status.Error(codes.Unavailable, "wallet idempotency is unavailable")
		} else {
			wallet, _, err = service.MutateBalanceIdempotently(ctx, req.UserId, req.Asset, req.Amount, "credit", req.GetIdempotencyKey())
		}
	} else {
		wallet, err = h.walletService.AddBalance(ctx, req.UserId, req.Asset, req.Amount)
	}
	if err != nil {
		return &pb.AddBalanceResponse{
			Success: false,
			Message: err.Error(),
		}, nil
	}

	return &pb.AddBalanceResponse{
		Success: true,
		Message: "Balance added successfully",
		Wallet:  toWalletResponse(wallet),
	}, nil
}

func (h *WalletHandler) LockBalance(ctx context.Context, req *pb.LockBalanceRequest) (*emptypb.Empty, error) {
	err := h.walletService.LockBalance(ctx, req.UserId, req.Asset, req.Amount, req.Reason)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "failed to lock balance: %v", err)
	}

	return &emptypb.Empty{}, nil
}

func (h *WalletHandler) UnlockBalance(ctx context.Context, req *pb.UnlockBalanceRequest) (*emptypb.Empty, error) {
	err := h.walletService.UnlockBalance(ctx, req.UserId, req.Asset, req.Amount)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "failed to unlock balance: %v", err)
	}

	return &emptypb.Empty{}, nil
}
