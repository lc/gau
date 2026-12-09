package httpclient

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/valyala/fasthttp"
)

// The body MakeRequest returns must stay valid after the response goes back
// to fasthttp's pool. doReq releases the response before its caller reads the
// body, so the returned slice aliases pooled memory that the next acquired
// response overwrites.
func TestMakeRequestBodySurvivesPoolReuse(t *testing.T) {
	const payload = "original-response-body-that-must-not-change"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, payload)
	}))
	defer server.Close()

	client := &fasthttp.Client{}
	for i := 0; i < 10; i++ {
		body, err := MakeRequest(client, server.URL, 0, 30)
		if err != nil {
			t.Fatalf("request failed: %v", err)
		}
		if string(body) != payload {
			t.Fatalf("unexpected body: %q", body)
		}
		// The released response goes back to the pool; the next acquired
		// response reuses its buffers. Overwriting it must not corrupt the
		// body MakeRequest already returned.
		resp := fasthttp.AcquireResponse()
		resp.SetBodyString("CORRUPTED-CORRUPTED-CORRUPTED-CORRUPTED-CORRUPTED")
		fasthttp.ReleaseResponse(resp)
		if string(body) != payload {
			t.Fatalf("iteration %d: returned body was corrupted after response reuse: %q", i, body)
		}
	}
}
