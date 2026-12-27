package turnbudget

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"
)

func TestInactivitySteadyEventsSurvivePastTenMinutes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, b := New(context.Background())
		defer b.Close()
		ctx, _ = WithTimeout(ctx, DefaultInactivityTimeout)
		for i := 0; i < 30; i++ {
			time.Sleep(time.Minute)
			Activity(ctx)
			synctest.Wait()
			if ctx.Err() != nil {
				t.Fatalf("healthy turn died at minute %d: %v", i+1, Error(ctx))
			}
		}
		time.Sleep(DefaultInactivityTimeout - time.Second)
		synctest.Wait()
		if ctx.Err() != nil {
			t.Fatal("expired before inactivity limit")
		}
		time.Sleep(time.Second)
		synctest.Wait()
		if !errors.Is(Error(ctx), ErrTimeout) {
			t.Fatal("silence did not time out")
		}
	})
}
func TestInactivityApprovalPauseAndWallCap(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, b := New(context.Background())
		defer b.Close()
		ctx, _ = WithTimeout(ctx, 10*time.Minute)
		time.Sleep(6 * time.Minute)
		b.Pause()
		b.Pause()
		time.Sleep(20 * time.Minute)
		Activity(ctx)
		b.Resume()
		time.Sleep(20 * time.Minute)
		if ctx.Err() != nil {
			t.Fatal("approval consumed inactivity")
		}
		b.Resume()
		time.Sleep(9 * time.Minute)
		synctest.Wait()
		if ctx.Err() != nil {
			t.Fatal("activity during approval did not reset")
		}
		time.Sleep(time.Minute)
		synctest.Wait()
		if !errors.Is(Error(ctx), ErrTimeout) {
			t.Fatal("resumed silence did not expire")
		}
		// No total limit: a turn waiting on a person, and one that stays
		// active, are both alive a day later.
		waiting, b2 := New(context.Background())
		defer b2.Close()
		waiting, _ = WithTimeout(waiting, time.Minute)
		b2.Pause()
		busy, b3 := New(context.Background())
		defer b3.Close()
		busy, _ = WithTimeout(busy, time.Minute)
		for range 24 * 60 * 2 {
			time.Sleep(30 * time.Second)
			Activity(busy)
		}
		synctest.Wait()
		if waiting.Err() != nil || busy.Err() != nil {
			t.Fatal("a turn was ended by a total time limit")
		}
	})
}
