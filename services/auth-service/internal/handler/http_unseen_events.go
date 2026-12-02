package handler

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"time"

	"metarang/auth-service/internal/lang"
	"metarang/auth-service/internal/middleware"
	pb "metarang/shared/pb/auth"
	levels "metarang/shared/pb/levels"
	"metarang/shared/pkg/helpers"
	"metarang/shared/pkg/unseenevents"
)

type unseenEventStore interface {
	Count(context.Context, uint64) (int64, error)
	List(context.Context, uint64) ([]unseenevents.Record, error)
	Find(context.Context, uint64, uint64) (unseenevents.Record, error)
	MarkSeen(context.Context, uint64, uint64) error
}

type unseenEventSummary struct {
	ID      string            `json:"id"`
	Type    unseenevents.Type `json:"type"`
	Title   string            `json:"title"`
	Message string            `json:"message"`
	*unseenPromotionSummary
	promotion *unseenevents.Promotion
}

type unseenPromotionSummary struct {
	LevelSlug       *string             `json:"level_slug"`
	LevelScore      *int32              `json:"level_score"`
	LevelGemPNGFile *string             `json:"level_gem_png_file"`
	UserCode        string              `json:"user_code"`
	Reward          unseenevents.Reward `json:"reward"`
}

type unseenLevelReference struct {
	ID   uint64  `json:"id"`
	Slug *string `json:"slug"`
}

type unseenLevelGem struct {
	ID      uint64 `json:"id"`
	LevelID uint64 `json:"level_id"`
	Name    string `json:"name"`
	PNGFile string `json:"png_file"`
}

func (h *HTTPAuthHandler) ListUnseenEvents(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	user, err := middleware.GetUserFromRequest(r)
	if err != nil {
		writeError(w, http.StatusUnauthorized, "authentication required")
		return
	}
	if h.unseenEvents == nil {
		writeError(w, http.StatusServiceUnavailable, "unseen events unavailable")
		return
	}
	records, err := h.unseenEvents.List(r.Context(), user.UserID)
	if err != nil {
		h.writeUnseenEventError(w, err)
		return
	}
	items := make([]unseenEventSummary, 0, len(records))
	var levelIDs []uint64
	for _, record := range records {
		item, err := summarizeUnseenEvent(record, h.locale)
		if err != nil {
			h.writeUnseenEventError(w, err)
			return
		}
		if item.promotion != nil {
			levelIDs = append(levelIDs, item.promotion.NewLevel.ID)
		}
		items = append(items, item)
	}
	if len(levelIDs) > 0 {
		if err := h.enrichPromotionSummaries(r.Context(), user.UserID, items, levelIDs); err != nil {
			h.writeUnseenEventError(w, err)
			return
		}
	}
	writeJSON(w, http.StatusOK, items)
}

func (h *HTTPAuthHandler) enrichPromotionSummaries(ctx context.Context, userID uint64, items []unseenEventSummary, levelIDs []uint64) error {
	metadata, err := h.unseenLevelMetadata(ctx, levelIDs)
	if err != nil {
		return err
	}
	citizen, err := h.userClient.GetUser(ctx, &pb.GetUserRequest{UserId: userID})
	if err != nil {
		return err
	}
	for i := range items {
		item := &items[i]
		if item.promotion == nil {
			continue
		}
		item.unseenPromotionSummary = &unseenPromotionSummary{
			UserCode: citizen.GetCode(), Reward: item.promotion.Reward,
		}
		if level := metadata[item.promotion.NewLevel.ID]; level != nil {
			item.LevelSlug, item.LevelScore = &level.Slug, &level.Score
			if gem := level.GetGem(); gem.GetPngFile() != "" {
				item.LevelGemPNGFile = &gem.PngFile
			}
		}
	}
	return nil
}

func (h *HTTPAuthHandler) GetUnseenEvent(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	// ServeMux also matches HEAD against GET patterns.
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	user, err := middleware.GetUserFromRequest(r)
	if err != nil {
		writeError(w, http.StatusUnauthorized, "authentication required")
		return
	}
	eventID, err := strconv.ParseUint(r.PathValue("event_id"), 10, 64)
	if err != nil || eventID == 0 {
		h.writeUnseenEventError(w, sql.ErrNoRows)
		return
	}
	if h.unseenEvents == nil {
		writeError(w, http.StatusServiceUnavailable, "unseen events unavailable")
		return
	}
	record, err := h.unseenEvents.Find(r.Context(), user.UserID, eventID)
	if err != nil {
		h.writeUnseenEventError(w, err)
		return
	}
	body, err := h.marshalUnseenEvent(r.Context(), record, time.Local)
	if err != nil {
		h.writeUnseenEventError(w, err)
		return
	}
	if err := h.unseenEvents.MarkSeen(r.Context(), user.UserID, eventID); err != nil {
		h.writeUnseenEventError(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	if _, err := w.Write(body); err != nil {
		log.Printf("write unseen event response: %v", err)
	}
}

func (h *HTTPAuthHandler) writeUnseenEventError(w http.ResponseWriter, err error) {
	if errors.Is(err, sql.ErrNoRows) {
		writeError(w, http.StatusNotFound, lang.T(h.locale, "unseen_events.not_found"))
		return
	}
	log.Printf("unseen events: %v", err)
	writeError(w, http.StatusInternalServerError, "internal server error")
}

func (h *HTTPAuthHandler) marshalUnseenEvent(ctx context.Context, record unseenevents.Record, location *time.Location) ([]byte, error) {
	summary, err := summarizeUnseenEvent(record, h.locale)
	if err != nil {
		return nil, err
	}
	// Keep nested IDs and all other payload values exactly as stored.
	var fields map[string]any
	decoder := json.NewDecoder(bytes.NewReader(record.Payload))
	decoder.UseNumber()
	if err := decoder.Decode(&fields); err != nil {
		return nil, err
	}
	localTime := record.OccurredAt.In(location)
	occurredAt := localTime.Format("2006-01-02 15:04:05")
	if record.Type == unseenevents.LevelUp || lang.NormalizeLocale(h.locale) == "fa" {
		occurredAt = helpers.FormatJalaliDateTime(localTime)
	}
	fields["id"] = summary.ID
	fields["type"] = summary.Type
	fields["message"] = summary.Message
	fields["occurred_at"] = occurredAt
	if promotion := summary.promotion; promotion != nil {
		ids := []uint64{promotion.NewLevel.ID}
		if promotion.PreviousLevel != nil {
			ids = append(ids, promotion.PreviousLevel.ID)
		}
		metadata, err := h.unseenLevelMetadata(ctx, ids)
		if err != nil {
			return nil, err
		}
		level := metadata[promotion.NewLevel.ID]
		fields["new_level"] = levelReference(promotion.NewLevel.ID, level)
		fields["previous_level"] = nil
		if previous := promotion.PreviousLevel; previous != nil {
			fields["previous_level"] = levelReference(previous.ID, metadata[previous.ID])
		}
		fields["gem"] = nil
		if gem := level.GetGem(); gem != nil {
			fields["gem"] = unseenLevelGem{ID: gem.Id, LevelID: gem.LevelId, Name: gem.Name, PNGFile: gem.PngFile}
		}
		delete(fields, "reward")
	}
	return json.Marshal(fields)
}

func levelReference(id uint64, level *levels.LevelMetadata) unseenLevelReference {
	ref := unseenLevelReference{ID: id}
	if level != nil {
		ref.Slug = &level.Slug
	}
	return ref
}

func (h *HTTPAuthHandler) unseenLevelMetadata(ctx context.Context, ids []uint64) (map[uint64]*levels.LevelMetadata, error) {
	if h.levelClient == nil {
		return nil, errors.New("levels service client unavailable")
	}
	response, err := h.levelClient.GetLevelMetadata(ctx, &levels.GetLevelMetadataRequest{LevelIds: ids})
	if err != nil {
		return nil, fmt.Errorf("get unseen event level metadata: %w", err)
	}
	metadata := make(map[uint64]*levels.LevelMetadata, len(response.GetLevels()))
	for _, level := range response.GetLevels() {
		metadata[level.GetId()] = level
	}
	return metadata, nil
}

func summarizeUnseenEvent(record unseenevents.Record, locale string) (unseenEventSummary, error) {
	item := unseenEventSummary{ID: strconv.FormatUint(record.ID, 10), Type: record.Type}
	var payload *struct {
		PreviousLevel *unseenevents.Level   `json:"previous_level"`
		NewLevel      *unseenevents.Level   `json:"new_level"`
		Reward        unseenevents.Reward   `json:"reward"`
		FeatureCode   string                `json:"feature_code"`
		Buyer         *unseenevents.Citizen `json:"buyer"`
		Seller        *unseenevents.Citizen `json:"seller"`
		Member        *unseenevents.Citizen `json:"member"`
	}
	if err := json.Unmarshal(record.Payload, &payload); err != nil {
		return item, err
	}
	if payload == nil {
		return item, errors.New("missing unseen event payload")
	}
	key := "unseen_events." + string(record.Type)
	item.Title = lang.T(locale, key+".title")
	switch record.Type {
	case unseenevents.LevelUp:
		if payload.NewLevel == nil || payload.NewLevel.ID == 0 {
			break
		}
		item.promotion = &unseenevents.Promotion{
			PreviousLevel: payload.PreviousLevel, NewLevel: *payload.NewLevel, Reward: payload.Reward,
		}
		if payload.PreviousLevel == nil {
			item.Message = lang.Tf(locale, key+".first", payload.NewLevel.Name)
		} else {
			item.Message = lang.Tf(locale, key+".message", payload.PreviousLevel.Name, payload.NewLevel.Name)
		}
	case unseenevents.FeatureSold:
		if payload.Buyer != nil {
			item.Message = lang.Tf(locale, key+".message", payload.Buyer.Name, payload.FeatureCode)
		}
	case unseenevents.BuyRequestAccepted:
		if payload.Seller != nil {
			item.Message = lang.Tf(locale, key+".message", payload.Seller.Name, payload.FeatureCode)
		}
	case unseenevents.DynastyMemberJoined:
		if payload.Member != nil {
			item.Message = lang.Tf(locale, key+".message", payload.Member.Name)
		}
	}
	if item.Message == "" {
		return item, fmt.Errorf("invalid payload for unseen event type %q", record.Type)
	}
	return item, nil
}
