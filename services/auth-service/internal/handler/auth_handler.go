// Package handler provides gRPC handlers for the auth service.
package handler

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/emptypb"

	"metarang/auth-service/internal/lang"
	"metarang/auth-service/internal/repository"
	"metarang/auth-service/internal/service"
	pb "metarang/shared/pb/auth"
	authpkg "metarang/shared/pkg/auth"
	"metarang/shared/pkg/helpers"
)

// PresenceToucher records that a validated token belongs to an active user.
type PresenceToucher interface {
	Touch(userID uint64)
}

type authHandler struct {
	pb.UnimplementedAuthServiceServer
	authService            service.AuthService
	accountSecurityService service.AccountSecurityService
	tokenRepo              repository.TokenRepository
	profilePhotoService    service.ProfilePhotoService
	presence               PresenceToucher
	locale                 string
}

// AuthHandlerOption configures optional handler dependencies.
type AuthHandlerOption func(*authHandler)

// WithAccountSecurityService wires the dedicated account security service.
func WithAccountSecurityService(svc service.AccountSecurityService) AuthHandlerOption {
	return func(h *authHandler) {
		h.accountSecurityService = svc
	}
}

// WithPresenceTracker records last_seen when ValidateToken succeeds.
// Other services authenticate through this RPC, so their auth middleware
// updates presence without writing the users table themselves.
func WithPresenceTracker(tracker PresenceToucher) AuthHandlerOption {
	return func(h *authHandler) {
		h.presence = tracker
	}
}

func RegisterAuthHandler(grpcServer *grpc.Server, authService service.AuthService, tokenRepo repository.TokenRepository, profilePhotoService service.ProfilePhotoService, locale string, opts ...AuthHandlerOption) pb.AuthServiceServer {
	h := NewAuthHandler(authService, tokenRepo, profilePhotoService, locale, opts...)
	pb.RegisterAuthServiceServer(grpcServer, h)
	return h
}

func (h *authHandler) Register(ctx context.Context, req *pb.RegisterRequest) (*pb.RegisterResponse, error) {
	validationErrors := make(map[string]string)

	if req.BackUrl == "" {
		t := helpers.GetLocaleTranslations(h.locale)
		validationErrors["back_url"] = fmt.Sprintf(t.Required, "back_url")
	}

	// If validation errors exist, return them
	if len(validationErrors) > 0 {
		encodedError := helpers.EncodeValidationError(validationErrors)
		return nil, status.Error(codes.InvalidArgument, encodedError)
	}

	url, err := h.authService.Register(ctx, req.BackUrl, req.Referral)
	if err != nil {
		if errors.Is(err, service.ErrUnauthorizedOAuthRedirect) {
			return nil, oauthRedirectDenied(h.locale)
		}
		// Check if it's a referral validation error
		if strings.Contains(err.Error(), "referral code does not exist") {
			t := helpers.GetLocaleTranslations(h.locale)
			validationErrors["referral"] = fmt.Sprintf(t.Invalid, "referral")
			encodedError := helpers.EncodeValidationError(validationErrors)
			return nil, status.Error(codes.InvalidArgument, encodedError)
		}
		return nil, status.Errorf(codes.Internal, "%s", lang.Tf(h.locale, "registration failed: %v", err))
	}

	return &pb.RegisterResponse{
		Url: url,
	}, nil
}

func (h *authHandler) Redirect(ctx context.Context, req *pb.RedirectRequest) (*pb.RedirectResponse, error) {
	url, _, err := h.authService.Redirect(ctx, req.RedirectTo, req.BackUrl)
	if err != nil {
		if errors.Is(err, service.ErrUnauthorizedOAuthRedirect) {
			return nil, oauthRedirectDenied(h.locale)
		}
		return nil, status.Errorf(codes.Internal, "%s", lang.Tf(h.locale, "redirect failed: %v", err))
	}

	return &pb.RedirectResponse{
		Url: url,
	}, nil
}

func (h *authHandler) Callback(ctx context.Context, req *pb.CallbackRequest) (*pb.CallbackResponse, error) {
	// Extract IP from gRPC metadata if available
	ip := extractIPFromContext(ctx)

	result, err := h.authService.Callback(ctx, req.State, req.Code, ip, req.WalletLogin)
	if err != nil {
		if errors.Is(err, service.ErrUnauthorizedOAuthRedirect) {
			return nil, oauthRedirectDenied(h.locale)
		}
		if errors.Is(err, service.ErrInvalidOAuthState) {
			return nil, &invalidOAuthStateError{status.New(codes.InvalidArgument, lang.Tf(h.locale, "invalid state value: %v", err))}
		}
		return nil, status.Errorf(codes.Internal, "%s", lang.Tf(h.locale, "callback failed: %v", err))
	}

	return &pb.CallbackResponse{
		Token:       result.Token,
		ExpiresAt:   result.ExpiresAt,
		RedirectUrl: result.RedirectURL,
	}, nil
}

func oauthRedirectDenied(locale string) error {
	return status.Error(codes.PermissionDenied, lang.T(locale, "unauthorized redirect"))
}

func (h *authHandler) GetMe(ctx context.Context, req *pb.GetMeRequest) (*pb.UserResponse, error) {
	userDetails, err := h.authService.GetMe(ctx, req.Token)
	if err != nil {
		return nil, status.Errorf(codes.Unauthenticated, "%s", lang.Tf(h.locale, "authentication failed: %v", err))
	}

	automaticLogout := userDetails.AutomaticLogout
	if automaticLogout == 0 {
		automaticLogout = 55
	}

	response := &pb.UserResponse{
		Id:                         userDetails.ID,
		Name:                       userDetails.Name,
		Code:                       userDetails.Code,
		AutomaticLogout:            automaticLogout,
		Level:                      nil, // Set below if available
		Image:                      h.profilePhotoService.ResolvePhotoURL(userDetails.Image),
		UnreadNotificationsCount:   userDetails.UnreadNotificationsCount,
		SocrePercentageToNextLevel: userDetails.ScorePercentageToNextLevel, // TYPO PRESERVED!
		HourlyProfitTimePercentage: userDetails.HourlyProfitTimePercentage,
		VerifiedKyc:                userDetails.VerifiedKYC,
		Birthdate:                  userDetails.Birthdate,
		HasWallet:                  userDetails.HasWallet,
		WalletAddress:              userDetails.WalletAddress,
		WalletLogin:                userDetails.WalletLogin,
	}

	if userDetails.Level != nil {
		response.Level = &pb.Level{
			Id:          userDetails.Level.ID,
			Title:       userDetails.Level.Title,
			Description: userDetails.Level.Description,
			Score:       userDetails.Level.Score,
			Slug:        userDetails.Level.Slug,
		}
	}

	return response, nil
}

func (h *authHandler) Logout(ctx context.Context, req *pb.LogoutRequest) (*emptypb.Empty, error) {
	// Validate token and get user
	user, err := h.tokenRepo.ValidateToken(ctx, req.Token)
	if err != nil {
		return nil, status.Errorf(codes.Unauthenticated, "%s", lang.Tf(h.locale, "invalid token: %v", err))
	}

	// Extract IP and UserAgent from request context (if available)
	// TODO: Extract from gRPC metadata
	ip := ""
	userAgent := ""

	if err := h.authService.Logout(ctx, user.ID, ip, userAgent); err != nil {
		return nil, status.Errorf(codes.Internal, "%s", lang.Tf(h.locale, "logout failed: %v", err))
	}

	return &emptypb.Empty{}, nil
}

func (h *authHandler) ValidateToken(ctx context.Context, req *pb.ValidateTokenRequest) (*pb.ValidateTokenResponse, error) {
	session, err := h.tokenRepo.ValidateTokenSession(ctx, req.Token)
	if err != nil || session == nil || session.User == nil {
		return &pb.ValidateTokenResponse{
			Valid: false,
		}, nil
	}

	if h.presence != nil {
		h.presence.Touch(session.User.ID)
	}

	return &pb.ValidateTokenResponse{
		Valid:       true,
		UserId:      session.User.ID,
		Email:       session.User.Email,
		WalletLogin: session.WalletLogin,
	}, nil
}

func (h *authHandler) RequestAccountSecurity(ctx context.Context, req *pb.RequestAccountSecurityRequest) (*emptypb.Empty, error) {
	userID, err := authenticatedUserID(ctx)
	if err != nil {
		return nil, err
	}

	// Validate time parameter
	validationErrors := make(map[string]string)

	t := helpers.GetLocaleTranslations(h.locale)
	switch {
	case req.TimeMinutes == 0:
		validationErrors["time"] = fmt.Sprintf(t.Required, "time")
	case req.TimeMinutes < 5 || req.TimeMinutes > 60:
		validationErrors["time"] = fmt.Sprintf(t.Invalid, "time")
	}

	// If validation errors exist, return them with field information
	if len(validationErrors) > 0 {
		encodedError := helpers.EncodeValidationError(validationErrors)
		return nil, status.Error(codes.InvalidArgument, encodedError)
	}

	if h.accountSecurityService == nil {
		return nil, status.Error(codes.Internal, "account security service is not configured")
	}
	if err := h.accountSecurityService.RequestAccountSecurity(ctx, userID, req.TimeMinutes, req.Phone); err != nil {
		return nil, mapAccountSecurityErrorWithFields(err, h.locale)
	}
	return &emptypb.Empty{}, nil
}

func (h *authHandler) CheckAccountSecurity(ctx context.Context, req *pb.CheckAccountSecurityRequest) (*pb.CheckAccountSecurityResponse, error) {
	userID := req.GetUserId()
	if userID == 0 {
		return nil, status.Error(codes.InvalidArgument, "user_id is required")
	}
	if err := authpkg.AuthorizeSelfOrService(ctx, userID); err != nil {
		return nil, err
	}
	if h.accountSecurityService == nil {
		return nil, status.Error(codes.Internal, "account security service is not configured")
	}
	unlocked, err := h.accountSecurityService.CheckAccountSecurity(ctx, userID)
	if err != nil {
		return nil, mapAccountSecurityErrorWithFields(err, h.locale)
	}
	return &pb.CheckAccountSecurityResponse{Unlocked: unlocked}, nil
}

func (h *authHandler) VerifyAccountSecurity(ctx context.Context, req *pb.VerifyAccountSecurityRequest) (*emptypb.Empty, error) {
	userID, err := authenticatedUserID(ctx)
	if err != nil {
		return nil, err
	}

	// Validate code parameter
	validationErrors := make(map[string]string)

	if req.Code == "" {
		t := helpers.GetLocaleTranslations(h.locale)
		validationErrors["code"] = fmt.Sprintf(t.Required, "code")
	} else if len(req.Code) != 6 {
		t := helpers.GetLocaleTranslations(h.locale)
		validationErrors["code"] = fmt.Sprintf(t.Len, "code", "6")
	} else {
		// Validate that code contains only digits
		allDigits := true
		for _, char := range req.Code {
			if char < '0' || char > '9' {
				allDigits = false
				break
			}
		}
		if !allDigits {
			t := helpers.GetLocaleTranslations(h.locale)
			validationErrors["code"] = fmt.Sprintf(t.Invalid, "code")
		}
	}

	// If validation errors exist, return them with field information
	if len(validationErrors) > 0 {
		encodedError := helpers.EncodeValidationError(validationErrors)
		return nil, status.Error(codes.InvalidArgument, encodedError)
	}

	if h.accountSecurityService == nil {
		return nil, status.Error(codes.Internal, "account security service is not configured")
	}
	if err := h.accountSecurityService.VerifyAccountSecurity(ctx, userID, req.Code, req.Ip, req.UserAgent); err != nil {
		return nil, mapAccountSecurityErrorWithFields(err, h.locale)
	}
	return &emptypb.Empty{}, nil
}

func (h *authHandler) SendMobileChangeCode(ctx context.Context, req *pb.SendMobileChangeCodeRequest) (*emptypb.Empty, error) {
	userID, err := authenticatedUserID(ctx)
	if err != nil {
		return nil, err
	}

	mobile := strings.TrimSpace(helpers.NormalizePersianNumbers(req.GetMobile()))
	if mobile == "" {
		t := helpers.GetLocaleTranslations(h.locale)
		encodedError := helpers.EncodeValidationError(map[string]string{
			"mobile": fmt.Sprintf(t.Required, "mobile"),
		})
		return nil, status.Error(codes.InvalidArgument, encodedError)
	}

	if err := h.authService.SendMobileChangeCode(ctx, userID, mobile); err != nil {
		return nil, mapMobileChangeError(err, h.locale)
	}
	return &emptypb.Empty{}, nil
}

func (h *authHandler) VerifyMobileChange(ctx context.Context, req *pb.VerifyMobileChangeRequest) (*emptypb.Empty, error) {
	userID, err := authenticatedUserID(ctx)
	if err != nil {
		return nil, err
	}

	code := strings.TrimSpace(helpers.NormalizePersianNumbers(req.GetCode()))
	validationErrors := make(map[string]string)
	t := helpers.GetLocaleTranslations(h.locale)
	switch {
	case code == "":
		validationErrors["code"] = fmt.Sprintf(t.Required, "code")
	case len(code) != 6:
		validationErrors["code"] = fmt.Sprintf(t.Len, "code", "6")
	default:
		allDigits := true
		for _, char := range code {
			if char < '0' || char > '9' {
				allDigits = false
				break
			}
		}
		if !allDigits {
			validationErrors["code"] = fmt.Sprintf(t.Invalid, "code")
		}
	}
	if len(validationErrors) > 0 {
		return nil, status.Error(codes.InvalidArgument, helpers.EncodeValidationError(validationErrors))
	}

	if err := h.authService.VerifyMobileChange(ctx, userID, code, req.GetIp(), req.GetUserAgent()); err != nil {
		return nil, mapMobileChangeError(err, h.locale)
	}
	return &emptypb.Empty{}, nil
}

func mapMobileChangeError(err error, locale string) error {
	validationErrors := make(map[string]string)
	t := helpers.GetLocaleTranslations(locale)

	switch {
	case errors.Is(err, service.ErrPhoneRequired):
		validationErrors["mobile"] = fmt.Sprintf(t.Required, "mobile")
		return status.Error(codes.InvalidArgument, helpers.EncodeValidationError(validationErrors))
	case errors.Is(err, service.ErrInvalidPhoneFormat):
		validationErrors["mobile"] = fmt.Sprintf(t.IranianMobile, "mobile")
		return status.Error(codes.InvalidArgument, helpers.EncodeValidationError(validationErrors))
	case errors.Is(err, service.ErrPhoneAlreadyTaken):
		validationErrors["mobile"] = fmt.Sprintf(t.Unique, "mobile")
		return status.Error(codes.InvalidArgument, helpers.EncodeValidationError(validationErrors))
	case errors.Is(err, service.ErrMobileResetLimitExceeded):
		validationErrors["mobile"] = lang.T(locale, "mobile reset limit exceeded")
		return status.Error(codes.InvalidArgument, helpers.EncodeValidationError(validationErrors))
	case errors.Is(err, service.ErrInvalidOTPCode):
		validationErrors["code"] = fmt.Sprintf(t.Invalid, "code")
		return status.Error(codes.InvalidArgument, helpers.EncodeValidationError(validationErrors))
	case errors.Is(err, service.ErrOTPExpired):
		validationErrors["code"] = fmt.Sprintf(t.Invalid, "code")
		return status.Error(codes.InvalidArgument, helpers.EncodeValidationError(validationErrors))
	case errors.Is(err, service.ErrOTPNotFound):
		return status.Errorf(codes.InvalidArgument, "%v", err)
	case errors.Is(err, service.ErrUserNotFound):
		return status.Errorf(codes.NotFound, "%v", err)
	case errors.Is(err, service.ErrVerificationRequestRateLimited), errors.Is(err, service.ErrVerificationAttemptRateLimited):
		return status.Errorf(codes.ResourceExhausted, "%v", err)
	default:
		return status.Errorf(codes.Internal, "%s", lang.Tf(locale, "mobile change operation failed: %v", err))
	}
}

func mapAccountSecurityErrorWithFields(err error, locale string) error {
	validationErrors := make(map[string]string)

	switch {
	case errors.Is(err, service.ErrInvalidOTPCode):
		t := helpers.GetLocaleTranslations(locale)
		validationErrors["code"] = fmt.Sprintf(t.Invalid, "code")
		encodedError := helpers.EncodeValidationError(validationErrors)
		return status.Error(codes.InvalidArgument, encodedError)
	case errors.Is(err, service.ErrPhoneRequired):
		t := helpers.GetLocaleTranslations(locale)
		validationErrors["phone"] = fmt.Sprintf(t.Required, "phone")
		encodedError := helpers.EncodeValidationError(validationErrors)
		return status.Error(codes.InvalidArgument, encodedError)
	case errors.Is(err, service.ErrInvalidPhoneFormat):
		t := helpers.GetLocaleTranslations(locale)
		validationErrors["phone"] = fmt.Sprintf(t.IranianMobile, "phone")
		encodedError := helpers.EncodeValidationError(validationErrors)
		return status.Error(codes.InvalidArgument, encodedError)
	case errors.Is(err, service.ErrPhoneAlreadyTaken):
		t := helpers.GetLocaleTranslations(locale)
		validationErrors["phone"] = fmt.Sprintf(t.Unique, "phone")
		encodedError := helpers.EncodeValidationError(validationErrors)
		return status.Error(codes.InvalidArgument, encodedError)
	case errors.Is(err, service.ErrInvalidUnlockDuration):
		t := helpers.GetLocaleTranslations(locale)
		validationErrors["time"] = fmt.Sprintf(t.Invalid, "time")
		encodedError := helpers.EncodeValidationError(validationErrors)
		return status.Error(codes.InvalidArgument, encodedError)
	case errors.Is(err, service.ErrAccountSecurityNotFound):
		return status.Errorf(codes.InvalidArgument, "%v", err)
	case errors.Is(err, service.ErrUserNotFound):
		return status.Errorf(codes.NotFound, "%v", err)
	case errors.Is(err, service.ErrAccountSecurityAlreadyUnlocked):
		return status.Errorf(codes.FailedPrecondition, "%v", err)
	case errors.Is(err, service.ErrVerificationRequestRateLimited):
		return status.Errorf(codes.ResourceExhausted, "%v", err)
	default:
		return status.Errorf(codes.Internal, "%s", lang.Tf(locale, "account security operation failed: %v", err))
	}
}

// extractIPFromContext extracts the IP address from gRPC metadata
// Looks for x-forwarded-for, x-real-ip, or peer address
func extractIPFromContext(ctx context.Context) string {
	md, ok := metadata.FromIncomingContext(ctx)
	if !ok {
		return ""
	}

	// Check for X-Forwarded-For header
	if values := md.Get("x-forwarded-for"); len(values) > 0 {
		// Take the first IP if multiple are present
		ips := strings.Split(values[0], ",")
		return strings.TrimSpace(ips[0])
	}

	// Check for X-Real-IP header
	if values := md.Get("x-real-ip"); len(values) > 0 {
		return values[0]
	}

	// Could also extract from peer.Peer if needed
	return ""
}
