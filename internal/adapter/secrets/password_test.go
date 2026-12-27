package secrets_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"

	"order-sync/internal/adapter/secrets"
)

type fakeAPI struct {
	value string
	err   error
	calls int
}

func (f *fakeAPI) GetSecretValue(context.Context, *secretsmanager.GetSecretValueInput, ...func(*secretsmanager.Options)) (*secretsmanager.GetSecretValueOutput, error) {
	f.calls++
	if f.err != nil {
		return nil, f.err
	}
	return &secretsmanager.GetSecretValueOutput{SecretString: &f.value}, nil
}

func TestPasswordIsCachedThenRefreshed(t *testing.T) {
	api := &fakeAPI{value: `{"username":"app","password":"one"}`}
	p := secrets.NewPassword(api, "arn", 50*time.Millisecond)
	get := func(want string) {
		t.Helper()
		if got, err := p.Get(context.Background()); err != nil || got != want {
			t.Fatalf("Get() = %q, %v; want %q", got, err, want)
		}
	}
	get("one")
	api.value = `{"password":"two"}`
	get("one") // still cached
	time.Sleep(60 * time.Millisecond)
	get("two") // rotated
	if api.calls != 2 {
		t.Errorf("calls = %d, want 2", api.calls)
	}

	api.err = errors.New("throttled")
	time.Sleep(60 * time.Millisecond)
	get("two") // keeps working on the old one
	calls := api.calls
	get("two")
	if api.calls != calls {
		t.Error("a failing Secrets Manager must not be called again at once")
	}
}

// hangingAPI answers only when the caller gives up.
type hangingAPI struct{}

func (hangingAPI) GetSecretValue(ctx context.Context, _ *secretsmanager.GetSecretValueInput, _ ...func(*secretsmanager.Options)) (*secretsmanager.GetSecretValueOutput, error) {
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(30 * time.Second):
		return nil, errors.New("the fetch has no deadline")
	}
}

func TestPasswordFetchHasADeadline(t *testing.T) {
	_, err := secrets.NewPassword(hangingAPI{}, "arn", time.Minute).Get(context.Background())
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("got %v, want a deadline", err)
	}
}

func TestPasswordErrors(t *testing.T) {
	for name, api := range map[string]*fakeAPI{
		"call fails":  {err: errors.New("denied")},
		"not JSON":    {value: "hunter2"},
		"no password": {value: `{"username":"app"}`},
	} {
		if got, err := secrets.NewPassword(api, "arn", time.Minute).Get(context.Background()); err == nil {
			t.Errorf("%s: got %q, want an error", name, got)
		}
	}
}
