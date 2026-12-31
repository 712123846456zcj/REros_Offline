package offline

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

func TestPartialResponsesAdvanceRevisionFromRequestNonce(t *testing.T) {
	partial := pbwire.AppendBytes(nil, 2, pbwire.AppendBytes(nil, 3, []byte{8, 1}))
	partial = pbwire.AppendUvarint(partial, 4, 35)
	partial = pbwire.AppendUvarint(partial, 5, 1)
	shops := pbwire.AppendBytes(nil, 2, pbwire.AppendBytes(nil, 17, []byte{8, 7}))
	shops = pbwire.AppendUvarint(shops, 4, 43)
	shops = pbwire.AppendUvarint(shops, 5, 1)
	s := &Server{
		log:              slog.New(slog.NewTextHandler(io.Discard, nil)),
		partialBody:      partial,
		partialAfterBody: partial, partialAfterGachaBody: partial, partialAfterGacha2Body: partial,
		partialSignInBody: partial, partialSignInAfterBody: partial,
		partialShopsBody: shops,
		cleared:          true,
	}
	call := func(path, nonce string) (int, []byte) {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		if nonce != "" {
			req.Header.Set("Nonce", nonce)
		}
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, req)
		return w.Code, w.Body.Bytes()
	}
	revision := func(body []byte) (uint64, uint64) {
		t.Helper()
		fs, err := pbwire.Decode(body)
		if err != nil {
			t.Fatalf("decode partial response: %v", err)
		}
		var rev, sync uint64
		for _, f := range fs {
			if f.Wire != 0 {
				continue
			}
			switch f.Num {
			case 4:
				rev = f.Var
			case 5:
				sync = f.Var
			}
		}
		return rev, sync
	}

	for _, tc := range []struct {
		name  string
		path  string
		nonce string
		want  uint64
	}{
		{"shops advances past client nonce", "/player/partial?proj=shops", "200", 201},
		{"shops advances again", "/player/partial?proj=shops", "201", 202},
		{"default projection advances", "/player/partial", "300", 301},
		{"sign_in projection advances", "/player/partial?proj=sign_ins", "301", 302},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, body := call(tc.path, tc.nonce)
			if code != http.StatusOK {
				t.Fatalf("status=%d body=%q", code, body)
			}
			rev, sync := revision(body)
			if rev != tc.want || sync != 1 {
				t.Fatalf("rev=%d sync=%d, want rev=%d sync=1", rev, sync, tc.want)
			}
		})
	}
	if code, _ := call("/player/partial?proj=shops", "not-a-number"); code != http.StatusBadRequest {
		t.Fatalf("invalid nonce status=%d, want 400", code)
	}
}
