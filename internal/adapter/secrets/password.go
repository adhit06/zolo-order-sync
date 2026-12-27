// Package secrets reads the database password from AWS Secrets Manager, so a
// rotated password is picked up without restarting anything.
package secrets

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"
)

// cacheFor bounds how long new connections can fail after a rotation. Open
// connections are not affected: Postgres checks the password only at login.
const cacheFor = time.Minute

const (
	// fetchTimeout matters because every new database connection waits here.
	fetchTimeout = 3 * time.Second
	// retryAfter spaces out attempts while Secrets Manager is failing.
	retryAfter = 5 * time.Second
)

// API is the one Secrets Manager call used.
type API interface {
	GetSecretValue(context.Context, *secretsmanager.GetSecretValueInput, ...func(*secretsmanager.Options)) (*secretsmanager.GetSecretValueOutput, error)
}

// Password caches the "password" field of one secret, the format RDS writes.
type Password struct {
	api API
	arn string
	ttl time.Duration

	mu      sync.Mutex
	value   string
	fetched time.Time
}

func NewPassword(api API, arn string, ttl time.Duration) *Password {
	return &Password{api: api, arn: arn, ttl: ttl}
}

// Source returns the password function for the database, or nil when no secret
// is configured and the password comes from the connection URL.
func Source(ctx context.Context, arn string) (func(context.Context) (string, error), error) {
	if arn == "" {
		return nil, nil
	}
	cfg, err := config.LoadDefaultConfig(ctx) // region and task role credentials
	if err != nil {
		return nil, fmt.Errorf("aws config: %w", err)
	}
	return NewPassword(secretsmanager.NewFromConfig(cfg), arn, cacheFor).Get, nil
}

func (p *Password) Get(ctx context.Context) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.value != "" && time.Since(p.fetched) < p.ttl {
		return p.value, nil
	}
	value, err := p.fetch(ctx)
	if err != nil {
		// An AWS hiccup must not cut off a database that still accepts the
		// password we have.
		if p.value != "" {
			slog.WarnContext(ctx, "could not refresh the database password, using the cached one", "error", err)
			p.fetched = time.Now().Add(min(retryAfter, p.ttl) - p.ttl)
			return p.value, nil
		}
		return "", err
	}
	p.value, p.fetched = value, time.Now()
	return value, nil
}

func (p *Password) fetch(ctx context.Context) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()
	out, err := p.api.GetSecretValue(ctx, &secretsmanager.GetSecretValueInput{SecretId: &p.arn})
	if err != nil {
		return "", fmt.Errorf("get secret: %w", err)
	}
	if out.SecretString == nil {
		return "", errors.New("secret has no string value")
	}
	var secret struct {
		Password string `json:"password"`
	}
	// The parse error is dropped on purpose: it can quote the secret.
	if json.Unmarshal([]byte(*out.SecretString), &secret) != nil || secret.Password == "" {
		return "", errors.New(`secret is not JSON with a "password" field`)
	}
	return secret.Password, nil
}
