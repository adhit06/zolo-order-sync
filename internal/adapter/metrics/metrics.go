// Package metrics counts what happens to jobs and serves it to Prometheus.
package metrics

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"order-sync/internal/domain"
)

// Recorder implements usecase.Recorder and serves /metrics.
type Recorder struct {
	registry                                                       *prometheus.Registry
	enqueued, dispatched, succeeded, failed, deadLettered, retries *prometheus.CounterVec
	duration                                                       *prometheus.HistogramVec
}

// New also exposes the queue gauges, read from the database on every
// scrape. Every process reports the same values: aggregate them with max().
//
// Counters of the known tenants start at zero: a series that only appears with
// its first event is invisible to rate(), so the first failure would not alert.
func New(stats func(context.Context) (domain.QueueStats, error), tenants []string) *Recorder {
	registry := prometheus.NewRegistry()
	counter := func(name, help string) *prometheus.CounterVec {
		c := prometheus.NewCounterVec(prometheus.CounterOpts{Name: name, Help: help}, []string{"tenant"})
		registry.MustRegister(c)
		return c
	}
	r := &Recorder{
		registry:     registry,
		enqueued:     counter("order_sync_jobs_enqueued_total", "Jobs created."),
		dispatched:   counter("order_sync_jobs_dispatched_total", "Attempts to send a job to the ERP."),
		succeeded:    counter("order_sync_jobs_succeeded_total", "Jobs the ERP accepted."),
		failed:       counter("order_sync_jobs_failed_total", "Jobs failed permanently."),
		deadLettered: counter("order_sync_jobs_dead_lettered_total", "Jobs that used up their attempts."),
		retries:      counter("order_sync_job_retries_total", "Retries scheduled."),
		duration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "order_sync_duration_seconds",
			Help:    "Time from enqueue to acceptance by the ERP.",
			Buckets: []float64{.5, 1, 2, 5, 10, 30, 60, 120, 300, 900, 1800},
		}, []string{"tenant"}),
	}
	registry.MustRegister(r.duration, queueCollector{stats}, collectors.NewGoCollector())
	for _, tenant := range tenants {
		for _, c := range []*prometheus.CounterVec{r.enqueued, r.dispatched, r.succeeded, r.failed, r.deadLettered, r.retries} {
			c.WithLabelValues(tenant)
		}
		r.duration.WithLabelValues(tenant)
	}
	return r
}

func (r *Recorder) Handler() http.Handler {
	return promhttp.HandlerFor(r.registry, promhttp.HandlerOpts{})
}

func (r *Recorder) Enqueued(tenant string)     { r.enqueued.WithLabelValues(tenant).Inc() }
func (r *Recorder) Dispatched(tenant string)   { r.dispatched.WithLabelValues(tenant).Inc() }
func (r *Recorder) Failed(tenant string)       { r.failed.WithLabelValues(tenant).Inc() }
func (r *Recorder) DeadLettered(tenant string) { r.deadLettered.WithLabelValues(tenant).Inc() }
func (r *Recorder) Retried(tenant string)      { r.retries.WithLabelValues(tenant).Inc() }

func (r *Recorder) Succeeded(tenant string, age time.Duration) {
	r.succeeded.WithLabelValues(tenant).Inc()
	r.duration.WithLabelValues(tenant).Observe(age.Seconds())
}

var (
	depthDesc  = prometheus.NewDesc("order_sync_queue_jobs", "Unfinished jobs by status.", []string{"status"}, nil)
	oldestDesc = prometheus.NewDesc("order_sync_oldest_pending_job_age_seconds", "Age of the oldest job still waiting or in flight.", nil, nil)
	dueDesc    = prometheus.NewDesc("order_sync_due_orders", "Orders whose time to reach the ERP ran out in the last 5 minutes.", nil, nil)
	lateDesc   = prometheus.NewDesc("order_sync_late_orders", "Of the due orders, those that had not reached the ERP in time.", nil, nil)
)

type queueCollector struct {
	stats func(context.Context) (domain.QueueStats, error)
}

func (c queueCollector) Describe(ch chan<- *prometheus.Desc) {
	ch <- depthDesc
	ch <- oldestDesc
	ch <- dueDesc
	ch <- lateDesc
}

// Collect reports nothing when the database is unreachable: a missing gauge is
// honest, a zero would say the queue is empty.
func (c queueCollector) Collect(ch chan<- prometheus.Metric) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	s, err := c.stats(ctx)
	if err != nil {
		slog.Warn("queue stats unavailable", "error", err)
		return
	}
	for _, status := range []domain.Status{domain.StatusPending, domain.StatusInFlight, domain.StatusFailed, domain.StatusDead} {
		ch <- prometheus.MustNewConstMetric(depthDesc, prometheus.GaugeValue, float64(s.Jobs[status]), string(status))
	}
	ch <- prometheus.MustNewConstMetric(oldestDesc, prometheus.GaugeValue, s.OldestAge.Seconds())
	ch <- prometheus.MustNewConstMetric(dueDesc, prometheus.GaugeValue, float64(s.Due))
	ch <- prometheus.MustNewConstMetric(lateDesc, prometheus.GaugeValue, float64(s.Late))
}
