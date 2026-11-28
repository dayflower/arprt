package byos

import (
	"bytes"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	api "github.com/dayflower/arprt/api/v1alpha1"
	"github.com/dayflower/arprt/internal/artifact"
	"github.com/dayflower/arprt/internal/overlay"
	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func configureSleepOverlay(t *testing.T, c client.Client, cycle bool, scale *int32) {
	t.Helper()
	d := loadDevice(t, c)
	d.Spec.Sleep = &api.DeviceSleep{Start: "22:00", End: "06:00", TimeZone: "Asia/Tokyo"}
	if cycle {
		d.Spec.ScreenRef = nil
	}
	if err := c.Update(t.Context(), d); err != nil {
		t.Fatal(err)
	}
	editSleepScreen(t, c, func(sc *api.ArprtScreen) {
		sc.Spec.Overlay = &api.ScreenOverlay{Enabled: true, CycleCorners: cycle, Scale: scale}
		if !cycle {
			sc.Spec.Overlay.Position = string(overlay.BottomLeft)
		}
	})
}

func editSleepScreen(t *testing.T, c client.Client, edit func(*api.ArprtScreen)) {
	t.Helper()
	var sc api.ArprtScreen
	if err := c.Get(t.Context(), client.ObjectKey{Namespace: "arprt", Name: "screen"}, &sc); err != nil {
		t.Fatal(err)
	}
	edit(&sc)
	sc.Generation++
	if err := c.Update(t.Context(), &sc); err != nil {
		t.Fatal(err)
	}
}

func TestSleepOverlayPreservesDrawingAndNormalDelivery(t *testing.T) {
	for _, tc := range []struct {
		name   string
		cycle  bool
		corner overlay.Corner
	}{
		{"fixed", false, overlay.BottomLeft},
		{"cycling", true, overlay.TopRight},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, c, root := newTestServer(t, "http://unused.invalid")
			configureSleepOverlay(t, c, tc.cycle, nil)
			now := testInstant(t, "2026-11-28T21:59:45.5+09:00")
			s.now = func() time.Time { return now }
			base := pngFixture(t)
			calls := 0
			fixtureGET(s, base, &calls)
			h := auth()
			get := func() DisplayResponse {
				return decodeDisplay(t, request(s, http.MethodGet, devicePath+"/api/display", h, nil))
			}
			normal := get()
			editSleepScreen(t, c, func(sc *api.ArprtScreen) { sc.Spec.Overlay.ShowSleepState = true })
			if replay := get(); normal.Filename == "" || normal != replay || calls != 1 {
				t.Fatal("changing only showSleepState altered normal delivery or GET caching", normal, replay, calls)
			}
			d := loadDevice(t, c)
			uid := string(d.UID)
			before, err := s.Repository.Delivery(t.Context(), uid)
			if err != nil || before.Overlay == nil || before.Overlay.Drawing.Corner != tc.corner {
				t.Fatal("normal delivery lost its drawing", before, err)
			}
			corner, err := s.Repository.Corner(t.Context(), uid)
			if err != nil {
				t.Fatal(err)
			}
			now = testInstant(t, "2026-11-28T22:00:00+09:00")
			h["RSSI"], h["Battery-Charging"] = "-100", "1"
			sleep := get()
			if sleep.Status != 0 || sleep.RefreshRate != 28800 || sleep.Filename == "" || sleep.Filename == normal.Filename {
				t.Fatal("missing Sleep image", sleep)
			}
			drawing := before.Overlay.Drawing
			drawing.SleepUntil = "06:00"
			expected, err := overlay.ComposeResolved(t.Context(), base, before.Target, drawing)
			if err != nil || !bytes.Equal(imageBytes(t, s, sleep), expected) {
				t.Fatal("Sleep did not reuse the recorded drawing", err)
			}
			pvc, err := artifact.NewPVC(root)
			if err != nil {
				t.Fatal(err)
			}
			s, err = NewServer(s.Config, c, c, pvc)
			if err != nil {
				t.Fatal(err)
			}
			s.now = func() time.Time { return now }
			fixtureGET(s, base, &calls)
			now = now.Add(time.Minute)
			if replay := get(); replay.Filename != sleep.Filename || replay.ImageURL != sleep.ImageURL || replay.RefreshRate != 28740 ||
				!bytes.Equal(imageBytes(t, s, replay), expected) {
				t.Fatal("Sleep image changed after restart", replay)
			}
			if after, err := pvc.Delivery(t.Context(), uid); err != nil || !reflect.DeepEqual(before, after) || calls != 1 {
				t.Fatal("Sleep changed normal delivery or started a render", after, err, calls)
			}
			if afterCorner, err := pvc.Corner(t.Context(), uid); err != nil || !reflect.DeepEqual(corner, afterCorner) ||
				!artifact.EqualCycle(d.Status.ScreenCycle, loadDevice(t, c).Status.ScreenCycle) {
				t.Fatal("Sleep advanced the corner or turn", afterCorner, err)
			}
			now = testInstant(t, "2026-11-29T06:00:00+09:00")
			if tc.cycle {
				expireTurn(t, c)
			}
			if morning := get(); morning.Status != 0 || morning.Filename == "" || morning.Filename == sleep.Filename {
				t.Fatal("ordinary delivery did not resume", morning)
			}
		})
	}
}

func TestSleepOverlayFallbackAndFinalGate(t *testing.T) {
	for _, change := range []string{"legacy", "missing base", "layout", "storage", "device UID", "screen UID", "assignment", "target", "setting during composition", "credentials during composition", "awake during composition"} {
		t.Run(change, func(t *testing.T) {
			s, c, root := newTestServer(t, "http://unused.invalid")
			var scale *int32
			if change == "layout" {
				// The normal row fits at this scale, but the longer Sleep row does not.
				value := int32(3)
				scale = &value
			}
			configureSleepOverlay(t, c, false, scale)
			editSleepScreen(t, c, func(sc *api.ArprtScreen) { sc.Spec.Overlay.ShowSleepState = true })
			now := testInstant(t, "2026-11-28T21:00:00+09:00")
			s.now = func() time.Time { return now }
			calls := 0
			fixtureGET(s, pngFixture(t), &calls)
			normal := decodeDisplay(t, request(s, http.MethodGet, devicePath+"/api/display", auth(), nil))
			d := loadDevice(t, c)
			record, err := s.Repository.Delivery(t.Context(), string(d.UID))
			if err != nil || record.Overlay == nil || normal.Filename == "" {
				t.Fatal("test requires a recorded normal overlay", record, normal, err)
			}
			h := auth()
			switch change {
			case "legacy":
				record.Overlay = nil
				record.IssuedAt = record.IssuedAt.Add(time.Second)
				if err := s.Repository.RecordDelivery(t.Context(), record); err != nil {
					t.Fatal(err)
				}
			case "missing base":
				if err := os.Remove(filepath.Join(root, "blobs", record.Overlay.Base.ImageDigest+".png")); err != nil {
					t.Fatal(err)
				}
			case "device UID":
				if err := c.Delete(t.Context(), d); err != nil {
					t.Fatal(err)
				}
				d.UID, d.ResourceVersion, d.Status = "replacement-device", "", api.ArprtDeviceStatus{}
				if err := c.Create(t.Context(), d); err != nil {
					t.Fatal(err)
				}
			case "screen UID":
				var sc api.ArprtScreen
				if err := c.Get(t.Context(), client.ObjectKey{Namespace: "arprt", Name: "screen"}, &sc); err != nil {
					t.Fatal(err)
				}
				if err := c.Delete(t.Context(), &sc); err != nil {
					t.Fatal(err)
				}
				sc.UID, sc.ResourceVersion = "replacement-screen", ""
				if err := c.Create(t.Context(), &sc); err != nil {
					t.Fatal(err)
				}
			case "assignment":
				d.Spec.ScreenRef = nil
				if err := c.Update(t.Context(), d); err != nil {
					t.Fatal(err)
				}
			case "target":
				h["Width"] = "640"
			case "storage":
				s.Repository = &derivedErrorRepository{Repository: s.Repository}
			case "setting during composition":
				s.Repository = &derivedGateRepository{Repository: s.Repository, after: func() {
					editSleepScreen(t, c, func(sc *api.ArprtScreen) { sc.Spec.Overlay.ShowSleepState = false })
				}}
			case "credentials during composition":
				s.Repository = &derivedGateRepository{Repository: s.Repository, after: func() {
					var secret corev1.Secret
					if err := c.Get(t.Context(), client.ObjectKey{Namespace: "arprt", Name: "auth"}, &secret); err != nil {
						t.Fatal(err)
					}
					secret.Data["apiKey"] = []byte("AQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQE")
					if err := c.Update(t.Context(), &secret); err != nil {
						t.Fatal(err)
					}
				}}
			case "awake during composition":
				s.Repository = &derivedGateRepository{Repository: s.Repository, after: func() {
					now = testInstant(t, "2026-11-29T06:00:00+09:00")
				}}
			}
			now = testInstant(t, "2026-11-29T05:00:00+09:00")
			switch change {
			case "credentials during composition":
				if w := request(s, http.MethodGet, devicePath+"/api/display", h, nil); w.Code != http.StatusUnauthorized {
					t.Fatal("Sleep image bypassed final authorization", w.Code)
				}
			case "awake during composition":
				awake := decodeDisplay(t, request(s, http.MethodGet, devicePath+"/api/display", h, nil))
				if awake.Filename != normal.Filename || awake.RefreshRate != 300 {
					t.Fatal("Sleep image was returned after the window ended", awake)
				}
			default:
				expectSleepResponse(t, s, h, 3600)
			}
			if calls != 1 {
				t.Fatal("Sleep requested a render", calls)
			}
		})
	}
}
