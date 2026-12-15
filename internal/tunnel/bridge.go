package tunnel

import "net/http"

func (c *Client) RoundTrip(req *http.Request) (*http.Response, error) {
	r := req.Clone(req.Context())
	r.URL.Scheme = "http"
	r.URL.Host = "yassd.local"
	r.Host = "yassd.local"
	r.RequestURI = ""
	if c.srv.Token != "" {
		r.Header.Set("Authorization", "Bearer "+c.srv.Token)
	}
	return c.httpClient.Transport.RoundTrip(r)
}
