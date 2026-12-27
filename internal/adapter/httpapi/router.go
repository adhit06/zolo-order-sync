// Package httpapi is the HTTP side of the service. Echo stays inside it.
package httpapi

import (
	"log/slog"
	"net/http"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/labstack/echo/v4/middleware"
)

// NewRouter returns the API with all its routes.
func NewRouter() *echo.Echo {
	e := echo.New()
	e.HideBanner = true
	e.HidePort = true
	// Guard against clients that send slowly or hold idle connections.
	e.Server.ReadHeaderTimeout = 5 * time.Second
	e.Server.ReadTimeout = 10 * time.Second
	e.Server.IdleTimeout = 60 * time.Second
	e.Use(requestLog)
	e.Use(middleware.Recover())
	e.GET("/healthz", healthz)
	return e
}

// requestLog writes one line per request. Probes are skipped: they are noise.
func requestLog(next echo.HandlerFunc) echo.HandlerFunc {
	return func(c echo.Context) error {
		start := time.Now()
		if err := next(c); err != nil {
			c.Error(err) // writes the response, so the status below is final
		}
		path := c.Path() // the route, not the raw URL
		if path != "/healthz" && path != "/readyz" {
			slog.InfoContext(c.Request().Context(), "request",
				"method", c.Request().Method,
				"route", path,
				"status", c.Response().Status,
				"duration_ms", time.Since(start).Milliseconds())
		}
		return nil
	}
}

func healthz(c echo.Context) error {
	return c.JSON(http.StatusOK, map[string]string{"status": "ok"})
}
