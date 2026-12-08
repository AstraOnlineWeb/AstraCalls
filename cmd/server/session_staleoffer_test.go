package main

import (
	"testing"
	"time"
)

func TestOfferTooOld(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	cases := []struct {
		ts   time.Time
		want bool
	}{
		{time.Time{}, false},                // sem horário: toca
		{now, false},                        // ao vivo
		{now.Add(-20 * time.Second), false}, // atraso normal
		{now.Add(5 * time.Second), false},   // relógio do servidor adiantado
		{now.Add(-61 * time.Second), true},  // fila offline
		{now.Add(-10 * time.Minute), true},  // reconexão bem depois
	}
	for _, c := range cases {
		if got := offerTooOld(c.ts, now); got != c.want {
			t.Fatalf("offerTooOld(%v) = %v, want %v", now.Sub(c.ts), got, c.want)
		}
	}
}
