// Package observe defines metrics with a fixed, bounded label vocabulary by
// default. Opt-in device telemetry uses ArprtDevice names and namespaces.
package observe

import (
	"sync"
	"time"

	api "github.com/dayflower/arprt/api/v1alpha1"
	"github.com/prometheus/client_golang/prometheus"
	"sigs.k8s.io/controller-runtime/pkg/metrics"
)

var (
	Deliveries             = prometheus.NewCounterVec(prometheus.CounterOpts{Name: "arprt_deliveries_total", Help: "Display responses by delivery result; does not confirm device display."}, []string{"result"})
	MaintenanceLastSuccess = prometheus.NewGauge(prometheus.GaugeOpts{Name: "arprt_maintenance_last_success_timestamp_seconds", Help: "Unix timestamp of the last fully successful maintenance completion; zero before first success."})
	PlaylistAttempts       = prometheus.NewCounterVec(prometheus.CounterOpts{Name: "arprt_playlist_attempts_total", Help: "Skip playlist exploration by bounded outcome."}, []string{"outcome"})
	Renders                = prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: "arprt_render_duration_seconds", Help: "Completed render attempts, including failures.", Buckets: prometheus.DefBuckets}, []string{"transport", "outcome"})
	HTTPActive             = prometheus.NewGauge(prometheus.GaugeOpts{Name: "arprt_http_render_active", Help: "HTTP renderer execution slots in use."})
	Requests               = prometheus.NewCounterVec(prometheus.CounterOpts{Name: "arprt_requests_total", Help: "BYOS requests by bounded route and HTTP result."}, []string{"route", "result"})
	Rejected               = prometheus.NewCounter(prometheus.CounterOpts{Name: "arprt_request_rejections_total", Help: "Requests rejected by the admission limit."})
	StorageErrors          = prometheus.NewCounterVec(prometheus.CounterOpts{Name: "arprt_storage_errors_total", Help: "Storage faults by fixed operation."}, []string{"operation"})
	OverlayFallbacks       = prometheus.NewCounter(prometheus.CounterOpts{Name: "arprt_overlay_fallbacks_total", Help: "Overlay candidates falling back to their validated base image."})
	CollectionFailures     = prometheus.NewCounter(prometheus.CounterOpts{Name: "arprt_collection_failures_total", Help: "Invalid or unavailable completed Job output."})
	StorageBytes           = prometheus.NewGauge(prometheus.GaugeOpts{Name: "arprt_storage_bytes", Help: "Logical bytes in the managed data root, including Job runs."})
	StorageFree            = prometheus.NewGauge(prometheus.GaugeOpts{Name: "arprt_storage_free_bytes", Help: "Filesystem bytes available to the controller."})
	StorageLimit           = prometheus.NewGauge(prometheus.GaugeOpts{Name: "arprt_storage_limit_bytes", Help: "Configured managed storage admission limit."})
	Queue                  = prometheus.NewGauge(prometheus.GaugeOpts{Name: "arprt_job_queue_depth", Help: "Due Job pairs waiting for an execution slot."})
	Jobs                   = prometheus.NewGauge(prometheus.GaugeOpts{Name: "arprt_jobs_active", Help: "Nonterminal managed Jobs."})
	Devices                = prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "arprt_devices", Help: "Devices by last-seen state."}, []string{"state"})
	LastSeenAge            = prometheus.NewGauge(prometheus.GaugeOpts{Name: "arprt_device_last_seen_max_age_seconds", Help: "Maximum age of an observed device; never-seen devices are counted separately."})
	ArtifactAge            = prometheus.NewGauge(prometheus.GaugeOpts{Name: "arprt_artifact_oldest_age_seconds", Help: "Maximum age of latest successful artifacts."})
	Maintenance            = prometheus.NewCounterVec(prometheus.CounterOpts{Name: "arprt_maintenance_total", Help: "Maintenance passes by outcome."}, []string{"outcome"})
)

func init() {
	for _, result := range []string{"ready", "stale", "pending", "unknown"} {
		Deliveries.WithLabelValues(result)
	}
	metrics.Registry.MustRegister(Deliveries, MaintenanceLastSuccess, PlaylistAttempts, Renders, HTTPActive, Requests, Rejected, StorageErrors, OverlayFallbacks, CollectionFailures, StorageBytes, StorageFree, StorageLimit, Queue, Jobs, Devices, LastSeenAge, ArtifactAge, Maintenance)
}

func Render(transport string, started time.Time, err error) {
	outcome := "success"
	if err != nil {
		outcome = "failure"
	}
	Renders.WithLabelValues(transport, outcome).Observe(max(0, time.Since(started).Seconds()))
}

// MaintenanceSucceeded records the completion of an entire maintenance pass.
// Callers exclude failed and canceled passes before calling this function.
func MaintenanceSucceeded(completed time.Time) {
	Maintenance.WithLabelValues("success").Inc()
	MaintenanceLastSuccess.Set(float64(completed.UnixNano()) / 1e9)
}

var (
	deviceTelemetryLabels = []string{"device", "device_namespace"}
	deviceBatteryVoltage  = prometheus.NewDesc("arprt_device_battery_voltage", "Last reported battery voltage in volts.", deviceTelemetryLabels, nil)
	deviceBatteryPercent  = prometheus.NewDesc("arprt_device_battery_percent", "Last reported battery percentage.", deviceTelemetryLabels, nil)
	deviceLastSeen        = prometheus.NewDesc("arprt_device_last_seen_timestamp_seconds", "Unix timestamp of last observed device activity.", deviceTelemetryLabels, nil)
	deviceWiFiRSSI        = prometheus.NewDesc("arprt_device_wifi_rssi_dbm", "Last reported Wi-Fi signal strength in dBm.", deviceTelemetryLabels, nil)
)

// DeviceTelemetry exposes a complete snapshot of the latest device observations.
type DeviceTelemetry struct {
	mu      sync.Mutex
	samples []prometheus.Metric
}

func (t *DeviceTelemetry) Describe(ch chan<- *prometheus.Desc) {
	ch <- deviceBatteryVoltage
	ch <- deviceBatteryPercent
	ch <- deviceLastSeen
	ch <- deviceWiFiRSSI
}

func (t *DeviceTelemetry) Collect(ch chan<- prometheus.Metric) {
	t.mu.Lock()
	samples := t.samples
	t.mu.Unlock()
	for _, sample := range samples {
		ch <- sample
	}
}

// Update replaces the scraped gauges after a successful device list. A scrape
// sees one complete snapshot, including when a device or observation disappears.
func (t *DeviceTelemetry) Update(devices []api.ArprtDevice) {
	var samples []prometheus.Metric
	for _, d := range devices {
		if !d.DeletionTimestamp.IsZero() {
			continue
		}
		if battery := d.Status.Battery; battery != nil {
			if battery.Voltage != nil {
				samples = append(samples, prometheus.MustNewConstMetric(deviceBatteryVoltage, prometheus.GaugeValue, *battery.Voltage, d.Name, d.Namespace))
			}
			if battery.Percent != nil {
				samples = append(samples, prometheus.MustNewConstMetric(deviceBatteryPercent, prometheus.GaugeValue, *battery.Percent, d.Name, d.Namespace))
			}
		}
		if seen := d.Status.LastSeenAt; seen != nil {
			samples = append(samples, prometheus.MustNewConstMetric(deviceLastSeen, prometheus.GaugeValue, float64(seen.Unix()), d.Name, d.Namespace))
		}
		if network := d.Status.Network; network != nil && network.RSSI != nil {
			samples = append(samples, prometheus.MustNewConstMetric(deviceWiFiRSSI, prometheus.GaugeValue, float64(*network.RSSI), d.Name, d.Namespace))
		}
	}
	t.mu.Lock()
	t.samples = samples
	t.mu.Unlock()
}
