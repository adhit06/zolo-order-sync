package httpapi

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/labstack/echo/v4"

	"order-sync/internal/domain"
	"order-sync/internal/usecase"
)

type syncHandler struct{ sync usecase.Sync }

type jobResponse struct {
	OrderID   string        `json:"order_id"`
	Status    domain.Status `json:"status"`
	Attempts  int           `json:"attempts"`
	Reason    string        `json:"reason,omitempty"`
	UpdatedAt time.Time     `json:"updated_at"`
}

func (h syncHandler) enqueue(c echo.Context) error {
	id, err := orderID(c)
	if err != nil {
		return writeError(c, err)
	}
	job, err := h.sync.Enqueue(c.Request().Context(), id)
	if err != nil {
		return writeError(c, err)
	}
	c.Response().Header().Set(echo.HeaderLocation, "/orders/"+url.PathEscape(job.OrderID)+"/sync")
	return c.JSON(http.StatusAccepted, toResponse(job))
}

func (h syncHandler) status(c echo.Context) error {
	id, err := orderID(c)
	if err != nil {
		return writeError(c, err)
	}
	job, err := h.sync.Status(c.Request().Context(), id)
	if err != nil {
		return writeError(c, err)
	}
	return c.JSON(http.StatusOK, toResponse(job))
}

// orderID rejects what Postgres cannot even compare. No order has such an id.
func orderID(c echo.Context) (string, error) {
	id := c.Param("id")
	// Echo routes on RawPath, and then leaves the parameter escaped. RawPath is
	// empty when the path needed no special escaping and is decoded already.
	if c.Request().URL.RawPath != "" {
		decoded, err := url.PathUnescape(id)
		if err != nil {
			return "", domain.ErrOrderNotFound
		}
		id = decoded
	}
	if !utf8.ValidString(id) || strings.ContainsRune(id, 0) {
		return "", domain.ErrOrderNotFound
	}
	return id, nil
}

func toResponse(j domain.Job) jobResponse {
	return jobResponse{
		OrderID:   j.OrderID,
		Status:    j.Status,
		Attempts:  j.Attempts,
		Reason:    reason(j),
		UpdatedAt: j.UpdatedAt,
	}
}

// reason explains a problem to an order taker. It is empty when there is none.
func reason(j domain.Job) string {
	if j.LastError == "" || j.Status == domain.StatusSucceeded {
		return ""
	}
	switch j.Status {
	case domain.StatusFailed:
		return "Rejected: " + j.LastError
	case domain.StatusDead:
		return fmt.Sprintf("Gave up after %d attempts: %s", j.Attempts, j.LastError)
	default:
		return "Still trying: " + j.LastError
	}
}

// writeError maps domain errors to status codes. Anything else is logged and
// hidden behind a generic message.
func writeError(c echo.Context, err error) error {
	status, message := http.StatusInternalServerError, "something went wrong, please try again"
	var invalid *domain.ValidationError
	switch {
	case errors.Is(err, domain.ErrOrderNotFound), errors.Is(err, domain.ErrJobNotFound):
		status, message = http.StatusNotFound, err.Error()
	case errors.Is(err, domain.ErrOrderNotConfirmed):
		status, message = http.StatusConflict, err.Error()
	case errors.As(err, &invalid):
		status, message = http.StatusUnprocessableEntity, invalid.Msg
	default:
		slog.ErrorContext(c.Request().Context(), "request failed", "error", err)
	}
	return c.JSON(status, map[string]string{"error": message})
}
