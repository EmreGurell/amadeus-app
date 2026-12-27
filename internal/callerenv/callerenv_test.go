package callerenv

import (
	"context"
	"reflect"
	"testing"
)

func TestAppendSetsTheSessionAndDropsAnInheritedValue(t *testing.T) {
	ctx := WithSession(context.Background(), "sess-1")
	got := Append(ctx, []string{"A=1", "AMADEUS_SESSION_ID=forged", "B=2"})
	want := []string{"A=1", "B=2", "AMADEUS_SESSION_ID=sess-1"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("env = %v", got)
	}
}

func TestWithoutASessionTheVariableIsLeftOut(t *testing.T) {
	got := Append(context.Background(), []string{"A=1", "AMADEUS_SESSION_ID=inherited"})
	if !reflect.DeepEqual(got, []string{"A=1"}) {
		t.Fatalf("env = %v", got)
	}
	if SessionID(WithSession(context.Background(), "  ")) != "" {
		t.Fatal("a blank id must not mark the context")
	}
}

func TestAppendDoesNotChangeItsInput(t *testing.T) {
	in := []string{"A=1"}
	_ = Append(WithSession(context.Background(), "s"), in)
	if !reflect.DeepEqual(in, []string{"A=1"}) {
		t.Fatalf("input changed: %v", in)
	}
}
