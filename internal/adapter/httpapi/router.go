// Package httpapi is the HTTP side of the service. Echo stays inside it.
package httpapi

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/labstack/echo/v4/middleware"

	"order-sync/internal/usecase"
)

// Pinger reports whether a database connection can be obtained.
type Pinger interface {
	Ping(ctx context.Context) error
}

// NewRouter returns the API with all its routes. metrics may be nil.
func NewRouter(sync usecase.Sync, db Pinger, metrics http.Handler) *echo.Echo {
	e := NewOpsRouter(db, metrics)
	h := syncHandler{sync: sync}
	// Request logging sits inside tracing, so its lines carry the trace id.
	e.POST("/orders/:id/sync", h.enqueue, traced, requestLog)
	e.GET("/orders/:id/sync", h.status, traced, requestLog)
	return e
}

// NewOpsRouter serves only probes and metrics: all the worker needs.
func NewOpsRouter(db Pinger, metrics http.Handler) *echo.Echo {
	e := echo.New()
	e.HideBanner = true
	e.HidePort = true
	// Guard against clients that send slowly or hold idle connections.
	e.Server.ReadHeaderTimeout = 5 * time.Second
	e.Server.ReadTimeout = 10 * time.Second
	// Longer than the load balancer's 60s, so that it never reuses a connection
	// we are closing.
	e.Server.IdleTimeout = 75 * time.Second
	e.Use(middleware.Recover())
	// Without a deadline, an exhausted pool would leave handlers waiting forever.
	e.Use(middleware.ContextTimeout(5 * time.Second))
	e.GET("/healthz", healthz)
	e.GET("/readyz", readyz(db))
	if metrics != nil {
		e.GET("/metrics", echo.WrapHandler(metrics))
	}
	return e
}

// requestLog writes one line per order request. Probes are not logged.
func requestLog(next echo.HandlerFunc) echo.HandlerFunc {
	return func(c echo.Context) error {
		start := time.Now()
		if err := next(c); err != nil {
			c.Error(err) // writes the response, so the status below is final
		}
		id, _ := orderID(c) // empty if nobody could have such an order
		slog.InfoContext(c.Request().Context(), "request",
			"method", c.Request().Method,
			"route", c.Path(), // the route, not the raw URL
			"order_id", id,
			"status", c.Response().Status,
			"duration_ms", time.Since(start).Milliseconds())
		return nil
	}
}

// healthz is liveness: the process serves requests. It does not touch the
// database, or a database outage would get every task killed and restarted.
func healthz(c echo.Context) error {
	return c.JSON(http.StatusOK, map[string]string{"status": "ok"})
}

// readyz is readiness: this task can do useful work now. Ping takes a
// connection from the same pool the handlers use, so an exhausted pool fails.
func readyz(db Pinger) echo.HandlerFunc {
	return func(c echo.Context) error {
		ctx, cancel := context.WithTimeout(c.Request().Context(), time.Second)
		defer cancel()
		if err := db.Ping(ctx); err != nil {
			slog.WarnContext(ctx, "not ready", "error", err)
			return c.JSON(http.StatusServiceUnavailable, map[string]string{"status": "unavailable"})
		}
		return c.JSON(http.StatusOK, map[string]string{"status": "ready"})
	}
}
