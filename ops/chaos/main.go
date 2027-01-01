// Command chaos breaks a running compose stack on purpose, under a steady
// stream of orders, and then checks that no order was lost or booked twice.
// Run it with: make chaos
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"
)

var (
	baseline = flag.Duration("baseline", 2*time.Minute, "quiet time before the first failure")
	outage   = flag.Duration("outage", 10*time.Minute, "how long the ERP is down")
	mode     = flag.String("mode", "error_500", "how the ERP fails: error_500 or refuse")
	pace     = flag.Duration("pace", 500*time.Millisecond, "time between two orders")
)

const (
	slowERP       = 2 * time.Second  // so that workers are caught while they send
	deadFor       = 10 * time.Second // until a killed worker is replaced
	retryMax      = 2 * time.Minute  // the longest pause between two attempts
	settleTimeout = 2*retryMax + time.Minute
)

func main() {
	flag.Parse()
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	if err := run(ctx); err != nil {
		say("FAILED: %v", err)
		os.Exit(1)
	}
	say("PASSED")
}

var began = time.Now()

// say writes one line of the timeline.
func say(format string, args ...any) {
	fmt.Printf("%s  +%-7s %s\n", time.Now().Format(time.TimeOnly), time.Since(began).Round(time.Second), fmt.Sprintf(format, args...))
}

func run(ctx context.Context) error {
	s, err := connect(ctx)
	if err != nil {
		return err
	}
	defer s.db.Close()
	workers, err := s.workers(ctx)
	if err != nil {
		return err
	}
	if len(workers) < 2 {
		return fmt.Errorf("found %d workers, need 2", len(workers))
	}
	// Also when it is interrupted: the next person wants a working ERP.
	defer func() { _ = s.setERP(context.WithoutCancel(ctx), "ok", 0) }()
	if err := s.setERP(ctx, "ok", 0); err != nil {
		return err
	}

	background, stopBackground := context.WithCancel(ctx)
	defer stopBackground()
	var load, watch sync.WaitGroup
	streaming, stopStream := context.WithCancel(background)
	load.Go(func() { s.stream(streaming) })
	watch.Go(func() { s.watch(background) })

	killed, err := s.breakThings(ctx, workers)
	stopStream()
	load.Wait()
	if err != nil {
		return err
	}
	say("no more orders, waiting for the last ones")
	if err := s.settle(ctx, 0); err != nil {
		say("%v", err) // the verdict names them
	}
	stopBackground()
	watch.Wait()

	result, err := s.collect(ctx, killed)
	if err != nil {
		return err
	}
	fmt.Println(result.summary())
	return errors.Join(result.problems()...)
}

// breakThings returns the orders that the killed worker was sending.
func (s *stack) breakThings(ctx context.Context, workers []string) ([]string, error) {
	say("normal operation for %s, one order every %s", *baseline, *pace)
	if err := sleep(ctx, *baseline); err != nil {
		return nil, err
	}

	say("1. ERP DOWN (%s) for %s", *mode, *outage)
	if err := s.setERP(ctx, *mode, 0); err != nil {
		return nil, err
	}
	if err := sleep(ctx, *outage); err != nil {
		return nil, err
	}
	if err := s.setERP(ctx, "ok", 0); err != nil {
		return nil, err
	}
	say("   ERP up again")
	if err := s.settle(ctx, 10*time.Second); err != nil {
		return nil, err
	}
	say("   backlog gone")

	say("2. KILL -9 on a worker that is sending")
	if err := s.setERP(ctx, "slow", slowERP); err != nil {
		return nil, err
	}
	// Until every order that the ERP answered fast is out of the way.
	if err := sleep(ctx, time.Second); err != nil {
		return nil, err
	}
	killed, err := s.killBusyWorker(ctx)
	if err != nil {
		return nil, err
	}
	say("   killed while sending %s", strings.Join(killed, ", "))
	if err := sleep(ctx, deadFor); err != nil {
		return nil, err
	}
	if err := s.replaceWorkers(ctx, workers); err != nil {
		return nil, err
	}
	say("   replaced")
	if err := s.finished(ctx, killed); err != nil {
		return nil, err
	}
	say("   its orders were taken over and are in the ERP")

	say("3. ROLLING RESTART, as a deploy does it")
	for _, id := range workers {
		if err := s.restart(ctx, id); err != nil {
			return nil, err
		}
		say("   restarted %.12s", id)
	}
	if err := sleep(ctx, 5*time.Second); err != nil { // the new ones work too
		return nil, err
	}
	return killed, s.setERP(ctx, "ok", 0)
}

func sleep(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

// wait asks every half second until ok, and gives up after limit.
func wait(ctx context.Context, limit time.Duration, what string, ok func() (bool, error)) error {
	deadline := time.Now().Add(limit)
	for {
		done, err := ok()
		if err != nil || done {
			return err
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%s: not within %s", what, limit)
		}
		if err := sleep(ctx, 500*time.Millisecond); err != nil {
			return err
		}
	}
}
