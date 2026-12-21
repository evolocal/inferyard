package remote

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"tailscale.com/client/local"
	"tailscale.com/ipn"
)

type stubIPNTransport struct {
	notifies []ipn.Notify
}

func (s stubIPNTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	var body bytes.Buffer
	enc := json.NewEncoder(&body)
	if strings.HasSuffix(r.URL.Path, "/watch-ipn-bus") {
		for _, n := range s.notifies {
			_ = enc.Encode(n)
		}
	} else {
		body.WriteString("{}")
	}
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     make(http.Header),
		Body:       io.NopCloser(&body),
	}, nil
}

func TestRealTSNetWatchLoopEmitsErrorOnErrMessageWithoutState(t *testing.T) {
	needsLogin, stopped := ipn.NeedsLogin, ipn.Stopped
	errMsg := "registration denied"
	tr := stubIPNTransport{
		notifies: []ipn.Notify{
			{State: &needsLogin},
			{ErrMessage: &errMsg},
			{State: &stopped},
		},
	}
	b := &realTSNetBackend{}
	var got []TSNetStatus
	b.watchLoop(t.Context(), &local.Client{Transport: tr, OmitAuth: true}, func(st TSNetStatus) {
		got = append(got, st)
	})
	b.wg.Wait()

	foundErr := false
	for _, st := range got {
		if st.State == TSNetStateDisabled {
			break
		}
		if st.State == TSNetStateError && st.Error == errMsg {
			foundErr = true
			break
		}
	}
	if !foundErr {
		t.Fatalf("expected TSNetStateError(%q) before disabled, got %+v", errMsg, got)
	}
}
