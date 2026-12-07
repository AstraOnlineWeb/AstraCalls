package main

import (
	"errors"
	"fmt"
	"testing"

	"go.mau.fi/whatsmeow"
)

func TestIsStaleGroupAddressing(t *testing.T) {
	if !isStaleGroupAddressing(fmt.Errorf("%w %d", whatsmeow.ErrServerReturnedError, 421)) {
		t.Fatal("421 deveria ser reconhecido")
	}
	for _, e := range []error{nil, fmt.Errorf("%w %d", whatsmeow.ErrServerReturnedError, 4210), fmt.Errorf("%w %d", whatsmeow.ErrServerReturnedError, 479), errors.New("algo 421")} {
		if isStaleGroupAddressing(e) {
			t.Fatalf("não deveria reconhecer %v", e)
		}
	}
}
