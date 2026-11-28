package byos

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"testing"
	"time"

	api "github.com/dayflower/arprt/api/v1alpha1"
	"github.com/dayflower/arprt/internal/artifact"
	"github.com/dayflower/arprt/internal/jobrender"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func testInstant(t *testing.T, value string) time.Time {
	t.Helper()
	instant, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		t.Fatal(err)
	}
	return instant
}

func TestSleepSchedule(t *testing.T) {
	for _, tc := range []struct {
		name, zone, start, end, now, boundary string
		asleep                                bool
	}{
		{"before", "Asia/Tokyo", "22:00", "06:00", "2026-11-28T21:59:59.5+09:00", "2026-11-28T22:00:00+09:00", false},
		{"start inclusive", "Asia/Tokyo", "22:00", "06:00", "2026-11-28T22:00:00+09:00", "2026-11-29T06:00:00+09:00", true},
		{"after midnight", "Asia/Tokyo", "22:00", "06:00", "2026-11-29T01:00:00+09:00", "2026-11-29T06:00:00+09:00", true},
		{"end exclusive", "Asia/Tokyo", "22:00", "06:00", "2026-11-29T06:00:00+09:00", "2026-11-29T22:00:00+09:00", false},
		{"same day", "UTC", "12:00", "13:00", "2026-11-28T12:30:00Z", "2026-11-28T13:00:00Z", true},
		{"spring start gap", "America/New_York", "02:30", "04:00", "2026-03-08T06:59:59Z", "2026-03-08T07:00:00Z", false},
		{"spring end gap", "America/New_York", "01:00", "02:30", "2026-03-08T06:59:59Z", "2026-03-08T07:00:00Z", true},
		{"zero window", "America/New_York", "02:10", "02:50", "2026-03-08T07:00:00Z", "2026-03-09T06:10:00Z", false},
		{"half-hour gap", "Australia/Lord_Howe", "02:10", "03:00", "2026-10-03T15:29:59Z", "2026-10-03T15:30:00Z", false},
		{"fall first start", "America/New_York", "01:10", "01:20", "2026-11-01T05:09:59Z", "2026-11-01T05:10:00Z", false},
		{"fall last end", "America/New_York", "01:10", "01:20", "2026-11-01T05:40:00Z", "2026-11-01T06:20:00Z", true},
		{"overlap with following window", "America/New_York", "01:30", "01:15", "2026-11-01T05:20:00Z", "2026-11-02T06:15:00Z", true},
		{"skipped date", "Pacific/Apia", "22:00", "06:00", "2011-12-30T09:00:00Z", "2011-12-30T16:00:00Z", true},
		{"future leap year", "America/New_York", "22:00", "06:00", "2072-12-31T12:00:00Z", "2073-01-01T03:00:00Z", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			schedule := newSleepSchedule(&api.DeviceSleep{Start: tc.start, End: tc.end, TimeZone: tc.zone})
			asleep, boundary := schedule.at(testInstant(t, tc.now))
			if asleep != tc.asleep || !boundary.Equal(testInstant(t, tc.boundary)) {
				t.Fatalf("asleep=%v boundary=%v, want %v %s", asleep, boundary, tc.asleep, tc.boundary)
			}
		})
	}
}

func TestSleepPollSeconds(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		wait time.Duration
		want int
	}{{0, 1}, {time.Nanosecond, 1}, {2 * time.Second, 2}, {2*time.Second + time.Nanosecond, 3}, {25 * time.Hour, 86400}} {
		if got := pollSeconds(now, now.Add(tc.wait)); got != tc.want {
			t.Errorf("wait %s = %d, want %d", tc.wait, got, tc.want)
		}
	}
}

func expectSleepResponse(t *testing.T, s *Server, h map[string]string, seconds int) {
	t.Helper()
	w := request(s, http.MethodGet, devicePath+"/api/display", h, nil)
	var body map[string]json.RawMessage
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if w.Code != http.StatusOK || string(body["status"]) != "0" || string(body["refresh_rate"]) != fmt.Sprint(seconds) || body["image_url"] != nil || body["filename"] != nil {
		t.Fatalf("sleep response: HTTP %d %s", w.Code, w.Body.String())
	}
}

func TestSleepPreservesPlaylistTurnAndAvoidsOnDemandWork(t *testing.T) {
	s, c, playlist := skipServer(t, 2)
	now := testInstant(t, "2026-11-28T21:59:50.5+09:00")
	s.now = func() time.Time { return now }
	d := loadDevice(t, c)
	d.Spec.Sleep = &api.DeviceSleep{Start: "22:00", End: "06:00", TimeZone: "Asia/Tokyo"}
	if err := c.Update(t.Context(), d); err != nil {
		t.Fatal(err)
	}
	other := &api.ArprtDevice{ObjectMeta: metav1.ObjectMeta{Namespace: d.Namespace, Name: "other", UID: "other-uid"}, Spec: api.ArprtDeviceSpec{
		HardwareID: "02:00:00:00:00:02", AuthSecretRef: d.Spec.AuthSecretRef, PlaylistRef: &api.LocalReference{Name: playlist.Name},
	}}
	if err := c.Create(t.Context(), other); err != nil {
		t.Fatal(err)
	}
	var renders []string
	png := pngFixture(t)
	s.Jobs = demandExecutor(func(ctx context.Context, req jobrender.ExecutionRequest) (artifact.Metadata, error) {
		renders = append(renders, req.Screen)
		return s.Repository.Publish(ctx, artifact.Metadata{Unit: req.Unit, InputRevision: req.Revision, ScreenGeneration: 1,
			Sequence: uint64(len(renders)), AttemptID: fmt.Sprint(len(renders)), RenderedAt: time.Now()}, png)
	})
	get := func() DisplayResponse {
		return decodeDisplay(t, request(s, http.MethodGet, devicePath+"/api/display", auth(), nil))
	}
	first := get()
	if first.Status != 0 || first.Filename == "" || first.RefreshRate != 10 || get() != first || len(renders) != 1 {
		t.Fatal("regular delivery and its early replay must use the clipped interval", first, renders)
	}
	expireSkipTurn(t, c)
	before := loadDevice(t, c).Status
	corner, err := s.Repository.Corner(t.Context(), string(d.UID))
	if err != nil {
		t.Fatal(err)
	}
	now = testInstant(t, "2026-11-28T22:00:00+09:00")
	h := auth()
	h["RSSI"] = "-65"
	expectSleepResponse(t, s, h, 28800)
	now = testInstant(t, "2026-11-29T00:00:00.9+09:00")
	expectSleepResponse(t, s, h, 21600)
	after := loadDevice(t, c).Status
	if after.Network == nil || after.Network.RSSI == nil || *after.Network.RSSI != -65 || !artifact.EqualCycle(before.ScreenCycle, after.ScreenCycle) || !reflect.DeepEqual(before.Conditions, after.Conditions) || len(renders) != 1 {
		t.Fatal("sleep must observe telemetry without advancing delivery", after, renders)
	}
	if afterCorner, err := s.Repository.Corner(t.Context(), string(d.UID)); err != nil || !reflect.DeepEqual(corner, afterCorner) {
		t.Fatal("sleep modified the delivery record", afterCorner, err)
	}
	h = auth()
	h["ID"] = other.Spec.HardwareID
	otherResponse := decodeDisplay(t, request(s, http.MethodGet, "/arprt/devices/arprt/other/api/display", h, nil))
	if otherResponse.Status != 0 || otherResponse.Filename == "" || otherResponse.RefreshRate != 300 || len(renders) != 2 {
		t.Fatal("the other device on the playlist must poll normally", otherResponse, renders)
	}
	now = testInstant(t, "2026-11-29T06:00:00+09:00")
	if resumed := get(); resumed.Status != 0 || resumed.Filename == "" || resumed.RefreshRate != 300 || !reflect.DeepEqual(renders, []string{"screen", "screen", "screen-1"}) {
		t.Fatal("the next playlist entry must resume at the end boundary", resumed, renders)
	}
}

func TestSleepDoesNotConsumeRendererState(t *testing.T) {
	s, c, _ := newTestServer(t, "http://unused.invalid")
	sc := stateScreen(t, s, c, false)
	publishState(t, s, c, sc, 1)
	d := loadDevice(t, c)
	d.Spec.Sleep = &api.DeviceSleep{Start: "22:00", End: "06:00", TimeZone: "UTC"}
	if err := c.Update(t.Context(), d); err != nil {
		t.Fatal(err)
	}
	now := testInstant(t, "2026-11-29T05:00:00Z")
	s.now = func() time.Time { return now }
	before, _ := statePair(t, s)
	expectSleepResponse(t, s, auth(), 3600)
	if after, _ := statePair(t, s); !reflect.DeepEqual(before, after) {
		t.Fatal("sleep consumed the renderer candidate", after)
	}
	now = testInstant(t, "2026-11-29T06:00:00Z")
	got := decodeDisplay(t, request(s, http.MethodGet, devicePath+"/api/display", auth(), nil))
	_, pair := statePair(t, s)
	if got.Status != 0 || got.Filename == "" || pair.Generation != 1 || pair.LastConsumed != "candidate-1" {
		t.Fatal("the first awake delivery must consume the renderer candidate", got, pair)
	}
}

func TestSleepFirstPollAndInvalidTimeZone(t *testing.T) {
	s, c, _ := newTestServer(t, "http://unused.invalid")
	s.now = func() time.Time { return testInstant(t, "2026-11-29T05:00:00+09:00") }
	d := loadDevice(t, c)
	d.Spec.ScreenRef.Name = "missing"
	d.Spec.Sleep = &api.DeviceSleep{Start: "22:00", End: "06:00", TimeZone: "Asia/Tokyo"}
	if err := c.Update(t.Context(), d); err != nil {
		t.Fatal(err)
	}
	h := auth()
	h["Access-Token"] = "invalid"
	if w := request(s, http.MethodGet, devicePath+"/api/display", h, nil); w.Code != http.StatusUnauthorized {
		t.Fatal("sleep bypassed authentication", w.Code)
	}
	expectSleepResponse(t, s, auth(), 3600)
	d = loadDevice(t, c)
	if d.Status.ScreenCycle != nil || meta.FindStatusCondition(d.Status.Conditions, "Ready") != nil {
		t.Fatal("first sleep request examined delivery", d.Status)
	}
	d.Spec.Sleep.TimeZone = "Unknown/Zone"
	if err := c.Update(t.Context(), d); err != nil {
		t.Fatal(err)
	}
	if got := decodeDisplay(t, request(s, http.MethodGet, devicePath+"/api/display", auth(), nil)); got.Status != 202 || got.RefreshRate != 0 {
		t.Fatal("unresolved time zone must use the ordinary pending path", got)
	}
	d = loadDevice(t, c)
	if !meta.IsStatusConditionFalse(d.Status.Conditions, "SleepScheduleValid") {
		t.Fatal("missing invalid schedule diagnostic", d.Status.Conditions)
	}
	d.Spec.Sleep.TimeZone = "Asia/Tokyo"
	if err := c.Update(t.Context(), d); err != nil {
		t.Fatal(err)
	}
	expectSleepResponse(t, s, auth(), 3600)
	if meta.FindStatusCondition(loadDevice(t, c).Status.Conditions, "SleepScheduleValid") != nil {
		t.Fatal("correcting the time zone must clear the diagnostic")
	}
}
