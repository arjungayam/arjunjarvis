package bridge

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestCall(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Jarvis-Token") != "secret" {
			w.WriteHeader(http.StatusUnauthorized)
			io.WriteString(w, `{"ok":false,"error":"bad token"}`)
			return
		}
		var req request
		json.NewDecoder(r.Body).Decode(&req)
		switch req.Action {
		case "list_screens":
			io.WriteString(w, `{"ok":true,"result":[{"index":1,"name":"Built-in Retina Display"}]}`)
		default:
			io.WriteString(w, `{"ok":false,"error":"unknown action: `+req.Action+`"}`)
		}
	}))
	defer srv.Close()
	ctx := context.Background()

	got, err := New(srv.URL, "secret").Call(ctx, "list_screens", nil)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != `[{"index":1,"name":"Built-in Retina Display"}]` {
		t.Errorf("result = %s", got)
	}

	_, err = New(srv.URL, "secret").Call(ctx, "bogus", nil)
	var ae *ActionError
	if !errors.As(err, &ae) || ae.Msg != "unknown action: bogus" {
		t.Errorf("want ActionError, got %v", err)
	}

	if _, err := New(srv.URL, "wrong").Call(ctx, "list_screens", nil); err == nil {
		t.Error("want auth error")
	}
}
