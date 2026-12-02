package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"os"
	"strconv"
	"strings"
	"time"

	"metarang/dynasty-service/internal/models"
	"metarang/dynasty-service/internal/repository"
	"metarang/dynasty-service/internal/validation"
	"metarang/shared/pkg/helpers"
	"metarang/shared/pkg/unseenevents"
)

type NotificationPort interface {
	SendNotification(ctx context.Context, userID uint64, notificationType, title, message string, data map[string]string, sendSMS, sendEmail bool) error
}

type JoinRequestService struct {
	joinRequestRepo         *repository.JoinRequestRepository
	dynastyRepo             *repository.DynastyRepository
	familyRepo              *repository.FamilyRepository
	prizeRepo               *repository.PrizeRepository
	familyValidator         *validation.FamilyValidator
	notificationClient      NotificationPort
	notificationServiceAddr string
}

func NewJoinRequestService(
	joinRequestRepo *repository.JoinRequestRepository,
	dynastyRepo *repository.DynastyRepository,
	familyRepo *repository.FamilyRepository,
	prizeRepo *repository.PrizeRepository,
	familyValidator *validation.FamilyValidator,
	notificationClient NotificationPort,
	notificationServiceAddr string,
) *JoinRequestService {
	return &JoinRequestService{
		joinRequestRepo:         joinRequestRepo,
		dynastyRepo:             dynastyRepo,
		familyRepo:              familyRepo,
		prizeRepo:               prizeRepo,
		familyValidator:         familyValidator,
		notificationClient:      notificationClient,
		notificationServiceAddr: notificationServiceAddr,
	}
}

// SendJoinRequest creates and sends a join request
func (s *JoinRequestService) SendJoinRequest(ctx context.Context, fromUserID, toUserID uint64, relationship string, message *string, permissions *models.ChildPermission) (*models.JoinRequest, error) {
	if err := s.validateSendJoinRequest(ctx, fromUserID, toUserID, relationship); err != nil {
		return nil, err
	}

	if relationship == "offspring" {
		isUnder18, err := s.joinRequestRepo.CheckUserAge(ctx, toUserID)
		if err != nil {
			return nil, fmt.Errorf("failed to check user age: %w", err)
		}
		if isUnder18 && permissions == nil {
			return nil, &validation.ValidationError{
				Message: "دسترسی\u200cهای فرزند الزامی است.",
				Code:    400,
			}
		}
		if !isUnder18 && permissions != nil {
			return nil, fmt.Errorf("cannot set permissions for offspring over 18")
		}
	}

	messageTemplate, err := s.dynastyRepo.GetDynastyMessage(ctx, "reciever_message")
	if err != nil {
		return nil, fmt.Errorf("failed to get dynasty message: %w", err)
	}

	senderInfo, senderErr := s.joinRequestRepo.GetUserBasicInfo(ctx, fromUserID)
	receiverInfo, receiverErr := s.joinRequestRepo.GetUserBasicInfo(ctx, toUserID)

	now := time.Now()
	if filled := s.fillDynastyTemplate(messageTemplate, senderInfo, receiverInfo, relationship, now); filled != "" {
		message = &filled
	}

	joinRequest := &models.JoinRequest{
		FromUser:     fromUserID,
		ToUser:       toUserID,
		Status:       0, // 0=pending (per API spec)
		Relationship: relationship,
		Message:      message,
		CreatedAt:    now,
	}

	if err := s.joinRequestRepo.CreateJoinRequest(ctx, joinRequest); err != nil {
		return nil, fmt.Errorf("failed to create join request: %w", err)
	}

	// If permissions provided for offspring, store them unverified until the child accepts.
	if relationship == "offspring" && permissions != nil {
		permissions.UserID = toUserID
		permissions.Verified = false
		if err := s.joinRequestRepo.CreateChildPermission(ctx, permissions); err != nil {
			return nil, fmt.Errorf("failed to create child permissions: %w", err)
		}
	}

	if senderErr == nil && receiverErr == nil {
		s.notifyJoinRequestCreated(ctx, senderInfo, receiverInfo, relationship, messageTemplate)
	}

	return joinRequest, nil
}

func (s *JoinRequestService) validateSendJoinRequest(ctx context.Context, fromUserID, toUserID uint64, relationship string) error {
	if s.familyValidator == nil {
		return fmt.Errorf("family validator not initialized")
	}

	if err := s.familyValidator.ValidateRelationship(relationship); err != nil {
		return err
	}

	senderUnder18, err := s.joinRequestRepo.CheckUserAge(ctx, fromUserID)
	if err != nil {
		return fmt.Errorf("failed to check user age: %w", err)
	}

	if err := s.familyValidator.ValidateAddFamilyMember(ctx, fromUserID, toUserID, relationship, senderUnder18); err != nil {
		return err
	}

	dynasty, err := s.dynastyRepo.GetDynastyByUserID(ctx, fromUserID)
	if err != nil {
		return fmt.Errorf("failed to get dynasty: %w", err)
	}
	if dynasty == nil {
		return &validation.ValidationError{
			Message: "شما هیچ سلسله ای تاسیس نکرده اید.",
			Code:    403,
		}
	}

	family, err := s.familyRepo.GetFamilyByDynastyID(ctx, dynasty.ID)
	if err != nil {
		return fmt.Errorf("failed to get family: %w", err)
	}
	if family == nil {
		return fmt.Errorf("family not found")
	}

	return s.familyValidator.ValidateRelationshipLimits(ctx, family.ID, relationship)
}

// GetSentRequests retrieves sent join requests for a user
func (s *JoinRequestService) GetSentRequests(ctx context.Context, userID uint64, page, perPage int32) ([]*models.JoinRequest, int32, error) {
	return s.joinRequestRepo.GetSentRequests(ctx, userID, page, perPage)
}

// GetReceivedRequests retrieves received join requests for a user
func (s *JoinRequestService) GetReceivedRequests(ctx context.Context, userID uint64, page, perPage int32) ([]*models.JoinRequest, int32, error) {
	return s.joinRequestRepo.GetReceivedRequests(ctx, userID, page, perPage)
}

// GetJoinRequest retrieves a specific join request
func (s *JoinRequestService) GetJoinRequest(ctx context.Context, requestID, userID uint64) (*models.JoinRequest, error) {
	request, err := s.joinRequestRepo.GetJoinRequestByID(ctx, requestID)
	if err != nil {
		return nil, fmt.Errorf("failed to get join request: %w", err)
	}
	if request == nil {
		return nil, fmt.Errorf("join request not found")
	}

	// Authorize: user must be sender or receiver
	if request.FromUser != userID && request.ToUser != userID {
		return nil, fmt.Errorf("unauthorized to view this request")
	}

	return request, nil
}

// AcceptJoinRequest accepts a join request and adds member to family
func (s *JoinRequestService) AcceptJoinRequest(ctx context.Context, requestID, userID uint64) error {
	// Get join request
	request, err := s.joinRequestRepo.GetJoinRequestByID(ctx, requestID)
	if err != nil {
		return fmt.Errorf("failed to get join request: %w", err)
	}
	if request == nil {
		return fmt.Errorf("join request not found")
	}

	// Authorize: only receiver can accept, and only while the request is pending.
	if request.ToUser != userID {
		return fmt.Errorf("unauthorized to accept this request")
	}
	if err := ensurePendingJoinRequest(request); err != nil {
		return err
	}

	// Get requester's dynasty
	requestedUser := request.FromUser
	dynasty, err := s.dynastyRepo.GetDynastyByUserID(ctx, requestedUser)
	if err != nil {
		return fmt.Errorf("failed to get dynasty: %w", err)
	}
	if dynasty == nil {
		return fmt.Errorf("requester does not have a dynasty")
	}

	// Get family
	family, err := s.familyRepo.GetFamilyByDynastyID(ctx, dynasty.ID)
	if err != nil {
		return fmt.Errorf("failed to get family: %w", err)
	}

	// Add user to family
	member := &models.FamilyMember{
		FamilyID:     family.ID,
		UserID:       userID,
		Relationship: request.Relationship,
	}
	event := unseenevents.DynastyMembership{
		DynastyID:    dynasty.ID,
		Relationship: request.Relationship,
	}
	var prizeID uint64
	var prizeMessage string
	if s.prizeRepo != nil {
		prize, err := s.prizeRepo.GetPrizeByRelationship(ctx, request.Relationship)
		if err == nil && prize != nil {
			prizeID = prize.ID
			prizeMessage = s.requesterAcceptPrizeMessage(ctx, request)
			event.Reward = unseenevents.Reward{
				"psc":                          strconv.Itoa(prize.PSC),
				"satisfaction":                 strconv.FormatFloat(prize.Satisfaction, 'f', -1, 64),
				"introduction_profit_increase": strconv.FormatFloat(prize.IntroductionProfitIncrease, 'f', -1, 64),
				"accumulated_capital_reserve":  strconv.FormatFloat(prize.AccumulatedCapitalReserve, 'f', -1, 64),
				"data_storage":                 strconv.FormatFloat(prize.DataStorage, 'f', -1, 64),
			}
		}
	}
	prizeErr, err := s.joinRequestRepo.AcceptInvitation(ctx, request, member, event, prizeID, prizeMessage)
	if errors.Is(err, sql.ErrNoRows) {
		return ensurePendingJoinRequest(nil)
	}
	if err != nil {
		return err
	}
	if prizeErr != nil {
		log.Printf("failed to award dynasty prize: %v", prizeErr)
	}

	// Handle permissions for under-18 users
	requestedUserUnder18, _ := s.joinRequestRepo.CheckUserAge(ctx, requestedUser)
	receiverUserUnder18, _ := s.joinRequestRepo.CheckUserAge(ctx, userID)

	if requestedUserUnder18 && request.Relationship == "father" {
		// Give default dynasty permissions to requesting user
		defaultPerms, err := s.joinRequestRepo.GetDynastyPermission(ctx)
		if err == nil && defaultPerms != nil {
			childPerm := &models.ChildPermission{
				UserID:   requestedUser,
				Verified: true,
				BFR:      defaultPerms.BFR,
				SF:       defaultPerms.SF,
				W:        defaultPerms.W,
				JU:       defaultPerms.JU,
				DM:       defaultPerms.DM,
				PIUP:     defaultPerms.PIUP,
				PITC:     defaultPerms.PITC,
				PIC:      defaultPerms.PIC,
				ESOO:     defaultPerms.ESOO,
				COTB:     defaultPerms.COTB,
			}
			_ = s.joinRequestRepo.CreateChildPermission(ctx, childPerm)
		}
	} else if receiverUserUnder18 && request.Relationship == "offspring" {
		// Verify existing permissions
		existingPerm, _ := s.joinRequestRepo.GetChildPermission(ctx, userID)
		if existingPerm != nil {
			existingPerm.Verified = true
			_ = s.joinRequestRepo.UpdateChildPermission(ctx, userID, existingPerm)
		}
	}

	// Send accept notifications (best effort)
	s.notifyJoinRequestAccepted(ctx, request.FromUser, request.ToUser, request.Relationship, request.CreatedAt)

	return nil
}

// RejectJoinRequest rejects a join request
func (s *JoinRequestService) RejectJoinRequest(ctx context.Context, requestID, userID uint64) error {
	// Get join request
	request, err := s.joinRequestRepo.GetJoinRequestByID(ctx, requestID)
	if err != nil {
		return fmt.Errorf("failed to get join request: %w", err)
	}
	if request == nil {
		return fmt.Errorf("join request not found")
	}

	// Authorize: only receiver can reject, and only while the request is pending.
	if request.ToUser != userID {
		return fmt.Errorf("unauthorized to reject this request")
	}
	if err := ensurePendingJoinRequest(request); err != nil {
		return err
	}

	// Update request status to rejected (-1 per API spec)
	if err := s.joinRequestRepo.UpdateJoinRequestStatus(ctx, requestID, -1); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ensurePendingJoinRequest(nil)
		}
		return fmt.Errorf("failed to update request status: %w", err)
	}

	// Send reject notifications (best effort)
	s.notifyJoinRequestRejected(ctx, request.FromUser, request.ToUser)

	return nil
}

// DeleteJoinRequest deletes a join request
func (s *JoinRequestService) DeleteJoinRequest(ctx context.Context, requestID, userID uint64) error {
	// Get join request
	request, err := s.joinRequestRepo.GetJoinRequestByID(ctx, requestID)
	if err != nil {
		return fmt.Errorf("failed to get join request: %w", err)
	}
	if request == nil {
		return fmt.Errorf("join request not found")
	}

	// Authorize: only the sender can delete a still-pending request.
	if request.FromUser != userID {
		return fmt.Errorf("unauthorized to delete this request")
	}
	if err := ensurePendingJoinRequest(request); err != nil {
		return err
	}

	// Delete request
	if err := s.joinRequestRepo.DeleteJoinRequest(ctx, requestID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ensurePendingJoinRequest(nil)
		}
		return fmt.Errorf("failed to delete request: %w", err)
	}

	return nil
}

// GetUserBasicInfo retrieves basic user information
func (s *JoinRequestService) GetUserBasicInfo(ctx context.Context, userID uint64) (*models.UserBasic, error) {
	return s.joinRequestRepo.GetUserBasicInfo(ctx, userID)
}

// FormatRelationshipMessage formats dynasty messages with placeholders
func (s *JoinRequestService) FormatRelationshipMessage(message string, senderName, receiverName, relationship, date string) string {
	message = strings.ReplaceAll(message, "{sender}", senderName)
	message = strings.ReplaceAll(message, "{receiver}", receiverName)
	message = strings.ReplaceAll(message, "{relationship}", relationship)
	message = strings.ReplaceAll(message, "{date}", date)
	return message
}

func (s *JoinRequestService) fillDynastyTemplate(template string, sender, receiver *models.UserBasic, relationship string, when time.Time) string {
	if template == "" {
		return ""
	}
	if sender == nil {
		sender = &models.UserBasic{}
	}
	if receiver == nil {
		receiver = &models.UserBasic{}
	}
	relationshipTitle := s.getRelationshipTitle(relationship)
	result := template
	result = strings.ReplaceAll(result, "[sender-code]", sender.Code)
	result = strings.ReplaceAll(result, "[reciever-code]", receiver.Code)
	result = strings.ReplaceAll(result, "[sender-name]", sender.Name)
	result = strings.ReplaceAll(result, "[reciever-name]", receiver.Name)
	result = strings.ReplaceAll(result, "[relationship]", relationshipTitle)
	result = strings.ReplaceAll(result, "[created_at]", helpers.FormatJalaliDate(when))
	return result
}

func (s *JoinRequestService) getRelationshipTitle(relationship string) string {
	titles := map[string]string{
		"brother":   "برادر",
		"sister":    "خواهر",
		"offspring": "فرزند",
		"father":    "پدر",
		"mother":    "مادر",
		"husband":   "شوهر",
		"wife":      "زن",
		"owner":     "مالک",
	}
	if t, ok := titles[relationship]; ok {
		return t
	}
	return relationship
}

const joinNotificationTimeout = 20 * time.Second

func (s *JoinRequestService) notifyContext(ctx context.Context) (context.Context, context.CancelFunc) {
	// SMTP/SMS can outlive the inbound request deadline; keep delivery independent of client cancel.
	return context.WithTimeout(context.WithoutCancel(ctx), joinNotificationTimeout)
}

func (s *JoinRequestService) sendJoinNotification(ctx context.Context, userID uint64, notificationType, title, message string, data map[string]string, sendSMS, sendEmail bool) {
	if s.notificationClient == nil {
		return
	}
	message = firstNonEmpty(message, title)
	if message == "" {
		return
	}
	if err := s.notificationClient.SendNotification(ctx, userID, notificationType, title, message, data, sendSMS, sendEmail); err != nil {
		log.Printf("Warning: failed to send %s notification to user %d (sms=%t email=%t): %v", notificationType, userID, sendSMS, sendEmail, err)
	}
}

func (s *JoinRequestService) notifyJoinRequestCreated(ctx context.Context, senderInfo, receiverInfo *models.UserBasic, relationship, receiverTemplate string) {
	if s.notificationClient == nil || senderInfo == nil || receiverInfo == nil {
		return
	}
	ctx, cancel := s.notifyContext(ctx)
	defer cancel()

	requesterTemplate, err := s.dynastyRepo.GetDynastyMessage(ctx, "requester_confirmation_message")
	if err != nil {
		log.Printf("Warning: failed to load requester_confirmation_message: %v", err)
	}
	if requesterTemplate == "" {
		requesterTemplate = "درخواست پیوستن شما به سلسله برای کاربر [reciever-code] با نقش [relationship] ارسال شد."
	}
	if receiverTemplate == "" {
		receiverTemplate = "درخواست پیوستن به سلسله از طرف [sender-code] با نقش [relationship] برای شما ارسال شد."
	}
	now := time.Now()
	senderMsg := s.fillDynastyTemplate(requesterTemplate, senderInfo, receiverInfo, relationship, now)
	receiverMsg := s.fillDynastyTemplate(receiverTemplate, senderInfo, receiverInfo, relationship, now)
	senderSMS, senderEmail := s.joinRequestNotifyChannels(ctx, senderInfo.ID)
	receiverSMS, receiverEmail := s.joinRequestNotifyChannels(ctx, receiverInfo.ID)

	dynastyName := firstNonEmpty(senderInfo.Name, "خاندان "+senderInfo.Code)
	dynastyCode := firstNonEmpty(senderInfo.Code, fmt.Sprintf("%d", senderInfo.ID))
	submittedDate := helpers.FormatJalaliDate(now)
	submittedTime := helpers.FormatJalaliTime(now)
	relationshipTitle := s.getRelationshipTitle(relationship)
	baseURL := dynastyAppBaseURL()

	senderData := map[string]string{
		"side":          "sent",
		"relationship":  relationship,
		"Role":          relationshipTitle,
		"RequesterName": senderInfo.Name,
		"RequesterCode": senderInfo.Code,
		"ReceiverName":  receiverInfo.Name,
		"ReceiverCode":  receiverInfo.Code,
		"RecipientName": senderInfo.Name,
		"DynastyName":   dynastyName,
		"DynastyCode":   dynastyCode,
		"Message":       firstNonEmpty(senderMsg, relationshipTitle),
		"SubmittedDate": submittedDate,
		"SubmittedTime": submittedTime,
		"ManageURL":     baseURL + "/api/dynasty",
		"CancelURL":     baseURL + "/api/dynasty",
	}
	receiverData := map[string]string{
		"side":          "received",
		"relationship":  relationship,
		"Role":          relationshipTitle,
		"OwnerName":     receiverInfo.Name,
		"RequesterName": senderInfo.Name,
		"RequesterCode": senderInfo.Code,
		"ReceiverName":  receiverInfo.Name,
		"ReceiverCode":  receiverInfo.Code,
		"RecipientName": receiverInfo.Name,
		"DynastyName":   dynastyName,
		"DynastyCode":   dynastyCode,
		"Message":       firstNonEmpty(receiverMsg, relationshipTitle),
		"SubmittedDate": submittedDate,
		"SubmittedTime": submittedTime,
		"ManageURL":     baseURL + "/api/dynasty",
		"SecurityURL":   "https://rgb.irpsc.com/fa/security",
	}

	s.sendJoinNotification(ctx, senderInfo.ID, "dynasty_join_request", "درخواست پیوستن ارسال شد", senderMsg, senderData, senderSMS, senderEmail)
	s.sendJoinNotification(ctx, receiverInfo.ID, "dynasty_join_request", "درخواست پیوستن جدید", receiverMsg, receiverData, receiverSMS, receiverEmail)
}

func (s *JoinRequestService) joinRequestNotifyChannels(ctx context.Context, userID uint64) (sendSMS, sendEmail bool) {
	if s.joinRequestRepo == nil {
		return false, false
	}
	return s.joinRequestRepo.GetUserNotificationChannels(ctx, userID)
}

func (s *JoinRequestService) requesterAcceptPrizeMessage(ctx context.Context, request *models.JoinRequest) string {
	fallback := fmt.Sprintf("پاداش اضافه شدن به سلسله به عنوان %s", request.Relationship)
	if s.dynastyRepo == nil || request == nil {
		return fallback
	}
	template, err := s.dynastyRepo.GetDynastyMessage(ctx, "requester_accept_message")
	if err != nil || template == "" {
		return fallback
	}
	sender, _ := s.joinRequestRepo.GetUserBasicInfo(ctx, request.FromUser)
	receiver, _ := s.joinRequestRepo.GetUserBasicInfo(ctx, request.ToUser)
	if filled := s.fillDynastyTemplate(template, sender, receiver, request.Relationship, request.CreatedAt); filled != "" {
		return filled
	}
	return fallback
}

func ensurePendingJoinRequest(request *models.JoinRequest) error {
	if request == nil || request.Status != 0 {
		return &validation.ValidationError{
			Message: "این درخواست دیگر در انتظار تایید نیست.",
			Code:    403,
		}
	}
	return nil
}

func (s *JoinRequestService) notifyJoinRequestAccepted(ctx context.Context, requesterID, receiverID uint64, relationship string, createdAt time.Time) {
	if s.notificationClient == nil {
		return
	}
	ctx, cancel := s.notifyContext(ctx)
	defer cancel()

	requesterInfo, err := s.joinRequestRepo.GetUserBasicInfo(ctx, requesterID)
	if err != nil || requesterInfo == nil {
		log.Printf("Warning: skip join-request accept notification; requester %d lookup failed: %v", requesterID, err)
		return
	}
	receiverInfo, err := s.joinRequestRepo.GetUserBasicInfo(ctx, receiverID)
	if err != nil || receiverInfo == nil {
		log.Printf("Warning: skip join-request accept notification; receiver %d lookup failed: %v", receiverID, err)
		return
	}
	requesterTemplate, err := s.dynastyRepo.GetDynastyMessage(ctx, "requester_accept_message")
	if err != nil {
		log.Printf("Warning: failed to load requester_accept_message: %v", err)
	}
	receiverTemplate, err := s.dynastyRepo.GetDynastyMessage(ctx, "reciever_accept_message")
	if err != nil {
		log.Printf("Warning: failed to load reciever_accept_message: %v", err)
	}
	if requesterTemplate == "" {
		requesterTemplate = "درخواست پیوستن شما به سلسله توسط کاربر [reciever-code] تأیید شد."
	}
	if receiverTemplate == "" {
		receiverTemplate = "درخواست پیوستن به سلسله از طرف [sender-code] توسط شما تأیید شد."
	}
	if createdAt.IsZero() {
		createdAt = time.Now()
	}
	requesterMsg := s.fillDynastyTemplate(requesterTemplate, requesterInfo, receiverInfo, relationship, createdAt)
	receiverMsg := s.fillDynastyTemplate(receiverTemplate, requesterInfo, receiverInfo, relationship, createdAt)
	requesterSMS, requesterEmail := s.joinRequestNotifyChannels(ctx, requesterID)
	receiverSMS, receiverEmail := s.joinRequestNotifyChannels(ctx, receiverID)

	dynastyName := firstNonEmpty(requesterInfo.Name, "خاندان "+requesterInfo.Code)
	dynastyCode := firstNonEmpty(requesterInfo.Code, fmt.Sprintf("%d", requesterInfo.ID))
	acceptedAt := helpers.FormatJalaliDateTime(time.Now())
	relationshipTitle := s.getRelationshipTitle(relationship)
	baseURL := dynastyAppBaseURL()

	requesterData := map[string]string{
		"side":          "requester",
		"relationship":  relationship,
		"Role":          relationshipTitle,
		"RecipientName": requesterInfo.Name,
		"RequesterName": requesterInfo.Name,
		"RequesterCode": requesterInfo.Code,
		"ReceiverName":  receiverInfo.Name,
		"ReceiverCode":  receiverInfo.Code,
		"DynastyName":   dynastyName,
		"DynastyCode":   dynastyCode,
		"AcceptedBy":    receiverInfo.Name,
		"AcceptedAt":    acceptedAt,
		"DashboardURL":  baseURL + "/api/dynasty",
		"GuidelineURL":  baseURL + "/api/dynasty",
	}
	receiverData := map[string]string{
		"side":          "receiver",
		"relationship":  relationship,
		"Role":          relationshipTitle,
		"RecipientName": receiverInfo.Name,
		"RequesterName": requesterInfo.Name,
		"RequesterCode": requesterInfo.Code,
		"ReceiverName":  receiverInfo.Name,
		"ReceiverCode":  receiverInfo.Code,
		"DynastyName":   dynastyName,
		"DynastyCode":   dynastyCode,
		"AcceptedBy":    requesterInfo.Name,
		"AcceptedAt":    acceptedAt,
		"DashboardURL":  baseURL + "/api/dynasty",
		"GuidelineURL":  baseURL + "/api/dynasty",
	}

	s.sendJoinNotification(ctx, requesterID, "dynasty_join_request_accept", "پیوستن به خاندان تأیید شد", requesterMsg, requesterData, requesterSMS, requesterEmail)
	s.sendJoinNotification(ctx, receiverID, "dynasty_join_request_accept", "پیوستن به خاندان تأیید شد", receiverMsg, receiverData, receiverSMS, receiverEmail)
}

func (s *JoinRequestService) notifyJoinRequestRejected(ctx context.Context, requesterID, receiverID uint64) {
	if s.notificationClient == nil {
		return
	}
	ctx, cancel := s.notifyContext(ctx)
	defer cancel()

	requesterInfo, err := s.joinRequestRepo.GetUserBasicInfo(ctx, requesterID)
	if err != nil || requesterInfo == nil {
		log.Printf("Warning: skip join-request reject notification; requester %d lookup failed: %v", requesterID, err)
		return
	}
	receiverInfo, err := s.joinRequestRepo.GetUserBasicInfo(ctx, receiverID)
	if err != nil || receiverInfo == nil {
		log.Printf("Warning: skip join-request reject notification; receiver %d lookup failed: %v", receiverID, err)
		return
	}
	requesterTemplate, err := s.dynastyRepo.GetDynastyMessage(ctx, "requester_reject_message")
	if err != nil {
		log.Printf("Warning: failed to load requester_reject_message: %v", err)
	}
	receiverTemplate, err := s.dynastyRepo.GetDynastyMessage(ctx, "reciever_reject_message")
	if err != nil {
		log.Printf("Warning: failed to load reciever_reject_message: %v", err)
	}
	if requesterTemplate == "" {
		requesterTemplate = "درخواست پیوستن به سلسله شما توسط کاربر [reciever-code] رد شد!"
	}
	if receiverTemplate == "" {
		receiverTemplate = "درخواست پیوستن به سلسله از طرف [sender-code] توسط شما رد شد."
	}
	now := time.Now()
	requesterMsg := s.fillDynastyTemplate(requesterTemplate, requesterInfo, receiverInfo, "", now)
	receiverMsg := s.fillDynastyTemplate(receiverTemplate, requesterInfo, receiverInfo, "", now)
	requesterSMS, requesterEmail := s.joinRequestNotifyChannels(ctx, requesterID)
	receiverSMS, receiverEmail := s.joinRequestNotifyChannels(ctx, receiverID)

	dynastyName := firstNonEmpty(requesterInfo.Name, "خاندان "+requesterInfo.Code)
	dynastyCode := firstNonEmpty(requesterInfo.Code, fmt.Sprintf("%d", requesterInfo.ID))
	rejectedAt := helpers.FormatJalaliDateTime(now)
	baseURL := dynastyAppBaseURL()

	requesterData := map[string]string{
		"side":            "requester",
		"RecipientName":   requesterInfo.Name,
		"RequesterName":   requesterInfo.Name,
		"RequesterCode":   requesterInfo.Code,
		"ReceiverName":    receiverInfo.Name,
		"ReceiverCode":    receiverInfo.Code,
		"DynastyName":     dynastyName,
		"DynastyCode":     dynastyCode,
		"RejectedAt":      rejectedAt,
		"RejectionReason": firstNonEmpty(requesterMsg, "درخواست رد شد"),
		"ExploreURL":      baseURL + "/api/dynasty",
		"ProfileURL":      baseURL + "/api/user/profile",
	}
	receiverData := map[string]string{
		"side":            "receiver",
		"RecipientName":   receiverInfo.Name,
		"RequesterName":   requesterInfo.Name,
		"RequesterCode":   requesterInfo.Code,
		"ReceiverName":    receiverInfo.Name,
		"ReceiverCode":    receiverInfo.Code,
		"DynastyName":     dynastyName,
		"DynastyCode":     dynastyCode,
		"RejectedAt":      rejectedAt,
		"RejectionReason": firstNonEmpty(receiverMsg, "درخواست رد شد"),
		"ExploreURL":      baseURL + "/api/dynasty",
		"ProfileURL":      baseURL + "/api/user/profile",
	}

	s.sendJoinNotification(ctx, requesterID, "dynasty_join_request_reject", "درخواست پیوستن رد شد", requesterMsg, requesterData, requesterSMS, requesterEmail)
	s.sendJoinNotification(ctx, receiverID, "dynasty_join_request_reject", "درخواست پیوستن رد شد", receiverMsg, receiverData, receiverSMS, receiverEmail)
}

func dynastyAppBaseURL() string {
	base := strings.TrimSuffix(os.Getenv("APP_URL"), "/")
	if base == "" {
		return "https://rgb.irpsc.com"
	}
	return base
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// GetPrizeByRelationship retrieves dynasty prize by relationship type
func (s *JoinRequestService) GetPrizeByRelationship(ctx context.Context, relationship string) (*models.DynastyPrize, error) {
	if s.prizeRepo == nil {
		return nil, nil
	}
	return s.prizeRepo.GetPrizeByRelationship(ctx, relationship)
}

const joinRequestAcceptedStatus int16 = 1

// JoinRequestPrizeCollected reports whether the requester has already redeemed
// the awarded relationship prize. Pending and rejected requests are not collected.
func (s *JoinRequestService) JoinRequestPrizeCollected(ctx context.Context, request *models.JoinRequest, prizeID uint64) (bool, error) {
	if request == nil || prizeID == 0 || s.prizeRepo == nil {
		return false, nil
	}
	if request.Status != joinRequestAcceptedStatus {
		return false, nil
	}
	unclaimed, err := s.prizeRepo.CheckPrizeClaimed(ctx, request.FromUser, prizeID)
	if err != nil {
		return false, err
	}
	return !unclaimed, nil
}

// GetDefaultPermissions retrieves default dynasty permissions for offspring
func (s *JoinRequestService) GetDefaultPermissions(ctx context.Context) (*models.DynastyPermission, error) {
	return s.joinRequestRepo.GetDynastyPermission(ctx)
}
