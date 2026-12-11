package main

import (
	"errors"
	"fmt"
	"net/http"
	"testing"

	"go.mau.fi/whatsmeow"
)

// #58: sessão que não é admin recebe 403 do WhatsApp; não é erro interno.
func TestGroupAdminError(t *testing.T) {
	cases := []struct {
		err  error
		want int
	}{
		{fmt.Errorf("info query: %w", whatsmeow.ErrIQForbidden), http.StatusForbidden},
		{&whatsmeow.IQError{Code: 403, Text: "forbidden"}, http.StatusForbidden},
		{whatsmeow.ErrIQNotAuthorized, http.StatusForbidden},
		{errors.New("timeout"), http.StatusInternalServerError},
	}
	for _, c := range cases {
		if got, _ := groupAdminError(c.err); got != c.want {
			t.Errorf("%v: %d, esperava %d", c.err, got, c.want)
		}
	}
}
