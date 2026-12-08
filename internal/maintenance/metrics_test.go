package maintenance

import (
	"context"
	"errors"
	"maps"
	"testing"
	"time"

	api "github.com/dayflower/arprt/api/v1alpha1"
	"github.com/dayflower/arprt/internal/artifact"
	"github.com/dayflower/arprt/internal/observe"
	"github.com/prometheus/client_golang/prometheus"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/metrics"
)

type maintenanceReader struct {
	client.Reader
	fail   bool
	cancel context.CancelFunc
}

func (r *maintenanceReader) List(ctx context.Context, list client.ObjectList, opts ...client.ListOption) error {
	if r.cancel != nil {
		r.cancel()
	}
	if r.fail {
		return errors.New("injected read failure")
	}
	return r.Reader.List(ctx, list, opts...)
}

func TestMaintenanceCompletionMetrics(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := api.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	reader := &maintenanceReader{Reader: fake.NewClientBuilder().WithScheme(scheme).Build()}
	repo, err := artifact.NewPVC(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	started := time.Unix(1700000000, 0)
	completed := started.Add(17 * time.Second)
	clockCalls := 0
	m := &StorageMaintenance{Reader: reader, Repository: repo, Namespace: "arprt", now: func() time.Time {
		clockCalls++
		if clockCalls == 1 {
			return started
		}
		return completed
	}}
	success := metricValue(t, "success")
	failure := metricValue(t, "failure")
	reader.fail = true
	previous := metricValue(t, "timestamp")
	m.runOnce(t.Context())
	if got := metricValue(t, "timestamp"); got != previous {
		t.Fatal(got, previous)
	}
	reader.fail = false
	clockCalls = 0
	m.runOnce(t.Context())
	if got := metricValue(t, "timestamp"); got != float64(completed.Unix()) {
		t.Fatal("must use completion clock", got)
	}
	reader.fail = true
	m.runOnce(t.Context())
	if got := metricValue(t, "timestamp"); got != float64(completed.Unix()) {
		t.Fatal(got)
	}
	for _, fail := range []bool{false, true} {
		ctx, cancel := context.WithCancel(t.Context())
		reader.cancel, reader.fail = cancel, fail
		m.runOnce(ctx)
		cancel()
	}
	if got := metricValue(t, "success"); got-success != 1 {
		t.Fatal(got - success)
	}
	if got := metricValue(t, "failure"); got-failure != 2 {
		t.Fatal(got - failure)
	}
	if got := metricValue(t, "timestamp"); got != float64(completed.Unix()) {
		t.Fatal(got)
	}
}

func metricValue(t *testing.T, key string) float64 {
	t.Helper()
	families, err := metrics.Registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, family := range families {
		if family.GetName() == "arprt_maintenance_last_success_timestamp_seconds" && key == "timestamp" {
			return family.Metric[0].GetGauge().GetValue()
		}
		if family.GetName() == "arprt_maintenance_total" {
			for _, sample := range family.Metric {
				if len(sample.Label) == 1 && sample.Label[0].GetValue() == key {
					return sample.GetCounter().GetValue()
				}
			}
		}
	}
	return 0
}

func TestDeviceTelemetryMetrics(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := api.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	const namespace = "telemetry-test"
	seen := metav1.NewTime(time.Unix(1700000000, 0))
	silent := &api.ArprtDevice{
		ObjectMeta: metav1.ObjectMeta{Name: "test-silent", Namespace: namespace, UID: "test-silent-uid"},
		Status: api.ArprtDeviceStatus{
			Battery:    &api.BatteryStatus{Voltage: ptr.To(3.45)},
			LastSeenAt: &seen,
			Network:    &api.NetworkStatus{RSSI: ptr.To(int32(-59))},
		},
	}
	percentOnly := &api.ArprtDevice{
		ObjectMeta: metav1.ObjectMeta{Name: "test-percent", Namespace: namespace, UID: "test-percent-uid"},
		Status:     api.ArprtDeviceStatus{Battery: &api.BatteryStatus{Percent: ptr.To(0.0)}},
	}
	otherNamespace := silent.DeepCopy()
	otherNamespace.Namespace = "other-test"
	reader := fake.NewClientBuilder().WithScheme(scheme).WithObjects(silent, percentOnly, otherNamespace).Build()
	repo, err := artifact.NewPVC(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	m := &StorageMaintenance{Reader: reader, Repository: repo, Namespace: namespace}
	now := seen.Add(24 * time.Hour)
	collect := func() {
		t.Helper()
		if err := m.Collect(t.Context(), now); err != nil {
			t.Fatal(err)
		}
	}
	const voltage = "arprt_device_battery_voltage"
	const percent = "arprt_device_battery_percent"
	const lastSeen = "arprt_device_last_seen_timestamp_seconds"
	const rssi = "arprt_device_wifi_rssi_dbm"
	type sampleKey struct{ metric, device string }
	check := func(gatherer prometheus.Gatherer, want map[sampleKey]float64) {
		t.Helper()
		families, err := gatherer.Gather()
		if err != nil {
			t.Fatal(err)
		}
		got := make(map[sampleKey]float64)
		for _, family := range families {
			name := family.GetName()
			switch name {
			case voltage, percent, lastSeen, rssi:
			default:
				continue
			}
			for _, metric := range family.Metric {
				labels := make(map[string]string)
				for _, label := range metric.Label {
					labels[label.GetName()] = label.GetValue()
				}
				if metric.Gauge == nil || len(labels) != 2 || labels["device_namespace"] != namespace {
					t.Fatalf("unexpected gauge or labels for %s: %v", name, metric)
				}
				got[sampleKey{name, labels["device"]}] = metric.Gauge.GetValue()
			}
		}
		if !maps.Equal(got, want) {
			t.Fatalf("telemetry = %v, want %v", got, want)
		}
	}

	collect()
	check(metrics.Registry, nil)

	registry := prometheus.NewRegistry()
	m.DeviceTelemetry = &observe.DeviceTelemetry{}
	registry.MustRegister(m.DeviceTelemetry)
	collect()
	check(registry, map[sampleKey]float64{
		{voltage, silent.Name}:      3.45,
		{lastSeen, silent.Name}:     float64(seen.Unix()),
		{rssi, silent.Name}:         -59,
		{percent, percentOnly.Name}: 0,
	})

	if err := reader.Delete(t.Context(), silent); err != nil {
		t.Fatal(err)
	}
	collect()
	check(registry, map[sampleKey]float64{{percent, percentOnly.Name}: 0})
}
