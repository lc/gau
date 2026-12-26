package runner

import (
	"errors"
	"net"
	"reflect"
	"testing"

	"github.com/lc/gau/v2/pkg/providers"
	"github.com/valyala/fasthttp"
)

func TestInitKeepsProvidersAfterCommonCrawlError(t *testing.T) {
	c := &providers.Config{
		Timeout: 1,
		Client: &fasthttp.Client{
			Dial: func(string) (net.Conn, error) { return nil, errors.New("commoncrawl is down") },
		},
	}

	r := new(Runner)
	if err := r.Init(c, []string{"wayback", "commoncrawl", "otx", "urlscan"}, providers.Filters{}); err == nil {
		t.Error("Init did not return the commoncrawl error")
	}

	var got []string
	for _, p := range r.Providers {
		got = append(got, p.Name())
	}
	if want := []string{"wayback", "otx", "urlscan"}; !reflect.DeepEqual(got, want) {
		t.Errorf("got providers %v, want %v", got, want)
	}
}
