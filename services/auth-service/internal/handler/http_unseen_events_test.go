package handler

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "metarang/shared/pb/auth"
	levels "metarang/shared/pb/levels"
	sharedauth "metarang/shared/pkg/auth"
	"metarang/shared/pkg/unseenevents"
)

type unseenStoreStub struct {
	mu     sync.Mutex
	record unseenevents.Record
	seen   bool
}

func (s *unseenStoreStub) Count(ctx context.Context, userID uint64) (int64, error) {
	records, err := s.List(ctx, userID)
	return int64(len(records)), err
}

func (s *unseenStoreStub) List(_ context.Context, userID uint64) ([]unseenevents.Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if userID == 7 && !s.seen {
		return []unseenevents.Record{s.record}, nil
	}
	return nil, nil
}

func (s *unseenStoreStub) Find(ctx context.Context, userID, id uint64) (unseenevents.Record, error) {
	records, err := s.List(ctx, userID)
	if err != nil {
		return unseenevents.Record{}, err
	}
	if len(records) != 1 || records[0].ID != id {
		return unseenevents.Record{}, sql.ErrNoRows
	}
	return records[0], nil
}

func (s *unseenStoreStub) MarkSeen(_ context.Context, userID, id uint64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if userID != 7 || s.record.ID != id || s.seen {
		return sql.ErrNoRows
	}
	s.seen = true
	return nil
}

type unseenAuthStub struct{ pb.AuthServiceClient }

type unseenUserStub struct{ pb.UserServiceClient }

func (unseenUserStub) GetUser(context.Context, *pb.GetUserRequest, ...grpc.CallOption) (*pb.User, error) {
	return &pb.User{Code: "HM-42"}, nil
}

type unseenLevelsStub struct {
	levels.LevelServiceClient
	err    error
	onCall func([]uint64)
}

func (s unseenLevelsStub) GetLevelMetadata(_ context.Context, req *levels.GetLevelMetadataRequest, _ ...grpc.CallOption) (*levels.GetLevelMetadataResponse, error) {
	if s.onCall != nil {
		s.onCall(req.LevelIds)
	}
	if s.err != nil {
		return nil, s.err
	}
	response := &levels.GetLevelMetadataResponse{}
	for _, id := range req.LevelIds {
		switch id {
		case 3:
			response.Levels = append(response.Levels, &levels.LevelMetadata{Id: 3, Slug: "level-3", Score: 3000})
		case 4:
			response.Levels = append(response.Levels, &levels.LevelMetadata{
				Id: 4, Slug: "level-4", Score: 4000,
				Gem: &levels.LevelGem{
					Id: 14, LevelId: 4, Name: "Emerald", Description: "Full level gem",
					PngFile: "https://admin.example/uploads/gems/level-4.png",
				},
			})
		}
	}
	return response, nil
}

type unseenListStub struct {
	unseenStoreStub
	records []unseenevents.Record
}

func (s *unseenListStub) List(_ context.Context, _ uint64) ([]unseenevents.Record, error) {
	return s.records, nil
}

func TestUnseenEventListBatchesLevelMetadata(t *testing.T) {
	store := &unseenListStub{records: []unseenevents.Record{
		{ID: 534, Type: unseenevents.LevelUp, Payload: json.RawMessage(`{"new_level":{"id":3,"name":"Level 3"}}`)},
		{ID: 535, Type: unseenevents.LevelUp, Payload: json.RawMessage(`{"new_level":{"id":4,"name":"Level 4"}}`)},
	}}
	calls := 0
	h := &HTTPAuthHandler{
		userClient: unseenUserStub{}, unseenEvents: store, locale: "en",
		levelClient: unseenLevelsStub{onCall: func(ids []uint64) {
			calls++
			if !slices.Equal(ids, []uint64{3, 4}) {
				t.Errorf("metadata request IDs = %v, want [3 4]", ids)
			}
		}},
	}
	response := httptest.NewRecorder()
	h.ListUnseenEvents(response, unseenRequest(http.MethodGet, 7))
	if response.Code != http.StatusOK || calls != 1 {
		t.Fatalf("response = %d %s, metadata calls = %d", response.Code, response.Body, calls)
	}
	var body struct {
		Data []struct {
			ID       string  `json:"id"`
			LevelPNG *string `json:"level_gem_png_file"`
		} `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Data) != 2 || body.Data[0].ID != "534" || body.Data[0].LevelPNG != nil ||
		body.Data[1].ID != "535" || body.Data[1].LevelPNG == nil {
		t.Fatalf("unexpected event order or gem metadata: %s", response.Body)
	}
}

func (unseenAuthStub) GetMe(context.Context, *pb.GetMeRequest, ...grpc.CallOption) (*pb.UserResponse, error) {
	return &pb.UserResponse{Id: 7, UnreadNotificationsCount: 9}, nil
}

func unseenRequest(method string, userID uint64) *http.Request {
	r := httptest.NewRequest(method, "/api/unseen-events/535", nil)
	r.SetPathValue("event_id", "535")
	if userID != 0 {
		r = r.WithContext(context.WithValue(r.Context(), sharedauth.UserContextKey{}, &sharedauth.UserContext{UserID: userID}))
	}
	return r
}

func TestUnseenEventConsumption(t *testing.T) {
	record := unseenevents.Record{
		ID: 535, Type: unseenevents.LevelUp,
		Payload: json.RawMessage(`{"previous_level":{"id":3,"name":"Level 3"},"new_level":{"id":4,"name":"Level 4"},"reward":{"psc":"1.25"}}`),
	}
	store := &unseenStoreStub{record: record}
	h := &HTTPAuthHandler{
		authClient: unseenAuthStub{}, userClient: unseenUserStub{}, levelClient: unseenLevelsStub{},
		unseenEvents: store, locale: "EN",
	}
	check := func(handler http.HandlerFunc, method string, userID uint64, status int, body string) {
		t.Helper()
		response := httptest.NewRecorder()
		handler(response, unseenRequest(method, userID))
		if response.Code != status || !strings.Contains(response.Body.String(), body) {
			t.Fatalf("%s returned %d %s, want %d containing %q", method, response.Code, response.Body, status, body)
		}
	}
	check(h.GetMe, http.MethodGet, 7, 200, `"unseen_events_count":1`)
	check(h.ListUnseenEvents, http.MethodGet, 0, 401, "")
	check(h.ListUnseenEvents, http.MethodGet, 7, 200, `"id":"535"`)
	for _, field := range []string{
		`"level_slug":"level-4"`, `"level_score":4000`, `"user_code":"HM-42"`,
		`"level_gem_png_file":"https://admin.example/uploads/gems/level-4.png"`, `"reward":{"psc":"1.25"}`,
	} {
		check(h.ListUnseenEvents, http.MethodGet, 7, 200, field)
	}
	check(h.GetUnseenEvent, http.MethodGet, 8, 404, "")
	check(h.GetUnseenEvent, http.MethodHead, 7, 405, "")

	store.record.Payload = json.RawMessage(`{"new_level":false}`)
	check(h.GetUnseenEvent, http.MethodGet, 7, 500, "")
	store.record.Payload = json.RawMessage(`null`)
	check(h.GetUnseenEvent, http.MethodGet, 7, 500, "")
	if store.seen {
		t.Fatal("preparing a malformed event consumed it")
	}
	store.record = record
	h.levelClient = unseenLevelsStub{err: status.Error(codes.Internal, "metadata lookup failed")}
	check(h.GetUnseenEvent, http.MethodGet, 7, 500, "")
	check(h.GetMe, http.MethodGet, 7, 200, `"unseen_events_count":1`)
	h.levelClient = unseenLevelsStub{}

	results := make(chan int, 2)
	for range 2 {
		go func() {
			response := httptest.NewRecorder()
			h.GetUnseenEvent(response, unseenRequest(http.MethodGet, 7))
			results <- response.Code
		}()
	}
	first, second := <-results, <-results
	firstWon := first == 200 && second == 404
	secondWon := first == 404 && second == 200
	if !firstWon && !secondWon {
		t.Fatalf("concurrent consume returned %d and %d", first, second)
	}
	check(h.GetMe, http.MethodGet, 7, 200, `"unseen_events_count":0`)
	check(h.ListUnseenEvents, http.MethodGet, 7, 200, `"data":[]`)
}

func TestUnseenEventCalendar(t *testing.T) {
	record := unseenevents.Record{
		ID: 7, Type: unseenevents.LevelUp, OccurredAt: time.Date(2024, 3, 19, 22, 0, 1, 0, time.UTC),
		Payload: json.RawMessage(`{"previous_level":null,"new_level":{"id":4,"name":"Level 4"},"reward":{"psc":"1.25"}}`),
	}
	location := time.FixedZone("Tehran", 3*3600+30*60)
	for _, test := range []struct{ locale, date, message string }{
		{"en", "1403/01/01 01:30:01", "Congratulations"},
		{"fa", "1403/01/01 01:30:01", "تبریک"},
	} {
		h := &HTTPAuthHandler{locale: test.locale, levelClient: unseenLevelsStub{}}
		data, err := h.marshalUnseenEvent(context.Background(), record, location)
		if err != nil || !strings.Contains(string(data), test.date) || !strings.Contains(string(data), test.message) ||
			strings.Contains(string(data), `"reward"`) || !strings.Contains(string(data), `"previous_level":null`) ||
			!strings.Contains(string(data), `"new_level":{"id":4,"slug":"level-4"}`) ||
			!strings.Contains(string(data), `"gem":{"id":14,"level_id":4,"name":"Emerald","png_file":"https://admin.example/uploads/gems/level-4.png"}`) {
			t.Fatalf("%s event = %s, %v", test.locale, data, err)
		}
	}
}
