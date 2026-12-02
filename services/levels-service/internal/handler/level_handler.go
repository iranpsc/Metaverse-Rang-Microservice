package handler

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"metarang/levels-service/internal/service"
	pb "metarang/shared/pb/levels"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type LevelHandler struct {
	pb.UnimplementedLevelServiceServer
	service *service.LevelService
	appURL  string
}

func NewLevelHandler(service *service.LevelService, appURL string) *LevelHandler {
	return &LevelHandler{
		service: service,
		appURL:  strings.TrimSuffix(appURL, "/"),
	}
}

// GetUserLevel retrieves user's current level and progression
func (h *LevelHandler) GetUserLevel(ctx context.Context, req *pb.GetUserLevelRequest) (*pb.UserLevelResponse, error) {
	if req.UserId == 0 {
		return nil, status.Errorf(codes.InvalidArgument, "user_id is required")
	}

	userLevel, err := h.service.GetUserLevel(ctx, req.UserId)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "failed to get user level: %v", err)
	}

	return userLevel, nil
}

// GetAllLevels retrieves all levels in the system
func (h *LevelHandler) GetAllLevels(ctx context.Context, req *pb.GetAllLevelsRequest) (*pb.LevelsResponse, error) {
	levels, err := h.service.GetAllLevels(ctx)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "failed to get all levels: %v", err)
	}

	return &pb.LevelsResponse{
		Levels: levels,
	}, nil
}

// GetLevel retrieves a specific level by ID or slug
func (h *LevelHandler) GetLevel(ctx context.Context, req *pb.GetLevelRequest) (*pb.LevelResponse, error) {
	if req.LevelId == 0 && req.LevelSlug == "" {
		return nil, status.Errorf(codes.InvalidArgument, "level_id or level_slug is required")
	}

	level, err := h.service.GetLevel(ctx, req.LevelId, req.LevelSlug)
	if errors.Is(err, sql.ErrNoRows) || status.Code(err) == codes.NotFound {
		return nil, status.Errorf(codes.NotFound, "level not found: %v", err)
	}
	if err != nil {
		return nil, status.Errorf(codes.Internal, "failed to get level: %v", err)
	}

	return &pb.LevelResponse{
		Level: level,
	}, nil
}

// GetLevelMetadata returns summary and gem data for the requested level IDs.
func (h *LevelHandler) GetLevelMetadata(ctx context.Context, req *pb.GetLevelMetadataRequest) (*pb.GetLevelMetadataResponse, error) {
	levels, err := h.service.GetLevelMetadata(ctx, req.GetLevelIds())
	if err != nil {
		return nil, status.Errorf(codes.Internal, "failed to get level metadata: %v", err)
	}
	for _, level := range levels {
		if level.Gem != nil {
			level.Gem.PngFile = prefixLevelImageURL(h.appURL, level.Gem.PngFile)
		}
	}
	return &pb.GetLevelMetadataResponse{Levels: levels}, nil
}

// GetLevelGeneralInfo retrieves general information for a level
func (h *LevelHandler) GetLevelGeneralInfo(ctx context.Context, req *pb.GetLevelGeneralInfoRequest) (*pb.LevelGeneralInfoResponse, error) {
	if req.LevelId == 0 && req.LevelSlug == "" {
		return nil, status.Errorf(codes.InvalidArgument, "level_id or level_slug is required")
	}

	generalInfo, err := h.service.GetLevelGeneralInfo(ctx, req.LevelId, req.LevelSlug)
	if err != nil {
		// Level not found returns 404
		return nil, status.Errorf(codes.NotFound, "level not found: %v", err)
	}

	// generalInfo can be nil if not found (per API docs, return null with 200 OK)
	return &pb.LevelGeneralInfoResponse{
		GeneralInfo: generalInfo,
	}, nil
}

// GetLevelGem retrieves gem information for a level
func (h *LevelHandler) GetLevelGem(ctx context.Context, req *pb.GetLevelGemRequest) (*pb.LevelGemResponse, error) {
	if req.LevelId == 0 && req.LevelSlug == "" {
		return nil, status.Errorf(codes.InvalidArgument, "level_id or level_slug is required")
	}

	gem, err := h.service.GetLevelGem(ctx, req.LevelId, req.LevelSlug)
	if err != nil {
		// Level not found returns 404
		return nil, status.Errorf(codes.NotFound, "level not found: %v", err)
	}

	// gem can be nil if not found (per API docs, return null with 200 OK)
	return &pb.LevelGemResponse{
		Gem: gem,
	}, nil
}

// GetLevelGift retrieves gift information for a level
func (h *LevelHandler) GetLevelGift(ctx context.Context, req *pb.GetLevelGiftRequest) (*pb.LevelGiftResponse, error) {
	if req.LevelId == 0 && req.LevelSlug == "" {
		return nil, status.Errorf(codes.InvalidArgument, "level_id or level_slug is required")
	}

	gift, err := h.service.GetLevelGift(ctx, req.LevelId, req.LevelSlug)
	if err != nil {
		// Level not found returns 404
		return nil, status.Errorf(codes.NotFound, "level not found: %v", err)
	}

	// gift can be nil if not found (per API docs, return null with 200 OK)
	return &pb.LevelGiftResponse{
		Gift: gift,
	}, nil
}

// GetLevelLicenses retrieves license information for a level
func (h *LevelHandler) GetLevelLicenses(ctx context.Context, req *pb.GetLevelLicensesRequest) (*pb.LevelLicensesResponse, error) {
	if req.LevelId == 0 && req.LevelSlug == "" {
		return nil, status.Errorf(codes.InvalidArgument, "level_id or level_slug is required")
	}

	licenses, err := h.service.GetLevelLicenses(ctx, req.LevelId, req.LevelSlug)
	if err != nil {
		// Level not found returns 404
		return nil, status.Errorf(codes.NotFound, "level not found: %v", err)
	}

	// licenses can be nil if not found (per API docs, return null with 200 OK)
	return &pb.LevelLicensesResponse{
		Licenses: licenses,
	}, nil
}

// GetLevelPrizes retrieves prizes for a specific level
func (h *LevelHandler) GetLevelPrizes(ctx context.Context, req *pb.GetLevelPrizesRequest) (*pb.LevelPrizesResponse, error) {
	if req.LevelId == 0 && req.LevelSlug == "" {
		return nil, status.Errorf(codes.InvalidArgument, "level_id or level_slug is required")
	}

	prize, err := h.service.GetLevelPrizes(ctx, req.LevelId, req.LevelSlug)
	if err != nil {
		// Level not found returns 404
		return nil, status.Errorf(codes.NotFound, "level not found: %v", err)
	}

	// prize can be nil if not found (per API docs, return null with 200 OK)
	return &pb.LevelPrizesResponse{
		Prize: prize,
	}, nil
}

// ClaimPrize allows user to claim prize for reaching a level
func (h *LevelHandler) ClaimPrize(ctx context.Context, req *pb.ClaimPrizeRequest) (*pb.ClaimPrizeResponse, error) {
	if req.UserId == 0 {
		return nil, status.Errorf(codes.InvalidArgument, "user_id is required")
	}
	if req.LevelId == 0 {
		return nil, status.Errorf(codes.InvalidArgument, "level_id is required")
	}

	err := h.service.ClaimPrize(ctx, req.UserId, req.LevelId)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "failed to claim prize: %v", err)
	}

	return &pb.ClaimPrizeResponse{
		Success: true,
		Message: "Prize claimed successfully",
	}, nil
}
