// Licensed to the Apache Software Foundation (ASF) under one or more
// contributor license agreements. See the NOTICE file distributed with
// this work for additional information regarding copyright ownership.
// The ASF licenses this file to You under the Apache License, Version 2.0
// (the "License"); you may not use this file except in compliance with
// the License. You may obtain a copy of the License at
// http://www.apache.org/licenses/LICENSE-2.0
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.
package main

import (
	"bufio"
	"bytes"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/andybalholm/brotli"
)

const graphReplyLimit = 1 << 20

type graphHTTPSettings struct {
	Origin           string          `json:"origin"`
	Alias            json.RawMessage `json:"alias"`
	AuthorizationEnv string          `json:"authorizationEnv"`
	Roots            string          `json:"roots,omitempty"`
	UserAgent        string          `json:"userAgent"`
}

// Fetch rejects these destination ports before opening a socket.
const graphFetchBadPorts = " 1 7 9 11 13 15 17 19 20 21 22 23 25 37 42 43 53 69 77 79 87 95 101 102 103 104 109 110 111 113 115 117 119 123 135 137 139 143 161 179 389 427 465 512 513 514 515 526 530 531 532 540 548 554 556 563 587 601 636 989 990 993 995 1719 1720 1723 2049 3659 4045 4190 5060 5061 6000 6566 6665 6666 6667 6668 6669 6679 6697 10080 "

func graphFetchError(msg string) error { return checkpointFault("INTERNAL_ERROR", msg, 6) }
func graphReplyTooLarge() error {
	return planFault("GRAPH_TARGET", "Preparation response exceeds 1 MiB")
}
func unexpectedGraphReply() error {
	return planFault("GRAPH_TARGET", "Unexpected preparation response; target state requires inspection")
}

func (p graphHTTPSettings) client() (*http.Client, error) {
	tr := &http.Transport{
		// Only HTTP/1.1 is used. The POST has a nonempty body, no GetBody
		// function and no idempotency key, even on a reused connection.
		DisableCompression: true, MaxResponseHeaderBytes: 16384,
		MaxIdleConnsPerHost: 1, IdleConnTimeout: 4 * time.Second,
		DialContext: (&net.Dialer{Timeout: 10 * time.Second}).DialContext, TLSHandshakeTimeout: 10 * time.Second,
	}
	if p.Roots != "" {
		roots := x509.NewCertPool()
		if !roots.AppendCertsFromPEM([]byte(p.Roots)) {
			return nil, errors.New("Invalid graph preparation CA bundle")
		}
		tr.TLSClientConfig = &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}
	} else if extra := os.Getenv("NODE_EXTRA_CA_CERTS"); extra != "" && strings.HasPrefix(p.Origin, "https://") {
		// Match the SDK's optional additional anchors. Leave an explicitly
		// supplied SDK trust set untouched, and always verify the hostname.
		roots, err := x509.SystemCertPool()
		if err != nil {
			return nil, err
		}
		pem, err := os.ReadFile(extra)
		if err != nil || !roots.AppendCertsFromPEM(pem) {
			return nil, errors.New("Invalid graph preparation CA bundle")
		}
		tr.TLSClientConfig = &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}
	}
	return &http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, nil
}

// Decode exactly one response, then enforce the limit on decoded bytes. Unknown
// codings are delivered unchanged by Fetch, including mixed unknown chains.
func graphReplyBody(ctx context.Context, response *http.Response) ([]byte, error) {
	coding := strings.ToLower(strings.Join(response.Header.Values("Content-Encoding"), ","))
	codes := strings.Split(coding, ",")
	if len(codes) > 5 {
		return nil, graphFetchError("TypeError: fetch failed")
	}
	for i := range codes {
		codes[i] = strings.TrimSpace(codes[i])
		switch codes[i] {
		case "gzip", "x-gzip", "deflate", "br":
		default:
			codes = nil
		}
		if codes == nil {
			break
		}
	}
	var decoders []io.Closer
	defer func() {
		response.Body.Close()
		for i := len(decoders) - 1; i >= 0; i-- {
			decoders[i].Close()
		}
	}()
	wire := &graphWireReader{r: response.Body, ctx: ctx}
	var body io.Reader = wire
	for i := len(codes) - 1; i >= 0; i-- {
		input := bufio.NewReader(body)
		first, err := input.Peek(1)
		if errors.Is(err, io.EOF) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		var decoder io.ReadCloser
		switch codes[i] {
		case "deflate":
			if first[0]&15 == 8 {
				decoder, err = zlib.NewReader(input)
			} else {
				decoder = flate.NewReader(input)
			}
		case "br":
			decoder = io.NopCloser(brotli.NewReader(input))
		default:
			decoder, err = gzip.NewReader(input)
		}
		if err != nil {
			return nil, err
		}
		decoders = append(decoders, decoder)
		body = decoder
	}
	raw, err := io.ReadAll(io.LimitReader(body, graphReplyLimit+1))
	if len(raw) > graphReplyLimit {
		return nil, graphReplyTooLarge()
	}
	// Match Z_SYNC_FLUSH for a short compression trailer, but never accept
	// a transport-level truncation as a complete response.
	if len(codes) > 0 && errors.Is(err, io.ErrUnexpectedEOF) && !wire.failed {
		err = nil
	}
	return raw, err
}

type graphWireReader struct {
	r      io.Reader
	ctx    context.Context
	failed bool
}

func (r *graphWireReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	n, err := r.r.Read(p)
	if err != nil && !errors.Is(err, io.EOF) {
		r.failed = true
	}
	return n, err
}

// Replace invalid UTF-8 with the same maximal-subpart behavior as Buffer.toString.
func graphUTF8(data string) string {
	if utf8.ValidString(data) {
		return data
	}
	var out strings.Builder
	for len(data) > 0 {
		r, n := utf8.DecodeRuneInString(data)
		if r == utf8.RuneError && n == 1 {
			c := data[0]
			want := 0
			switch {
			case c >= 0xc2 && c <= 0xdf:
				want = 2
			case c >= 0xe0 && c <= 0xef:
				want = 3
			case c >= 0xf0 && c <= 0xf4:
				want = 4
			}
			for n < want && n < len(data) {
				b := data[n]
				if b&0xc0 != 0x80 || (n == 1 && ((c == 0xe0 && b < 0xa0) || (c == 0xed && b >= 0xa0) || (c == 0xf0 && b < 0x90) || (c == 0xf4 && b >= 0x90))) {
					break
				}
				n++
			}
		}
		out.WriteRune(r)
		data = data[n:]
	}
	return out.String()
}

func (p graphHTTPSettings) request(ctx context.Context, client *http.Client, query, expected string, invalidJSON func([]byte) error) error {
	u, err := url.Parse(p.Origin)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		return graphFetchError("TypeError: fetch failed")
	}
	auth := ""
	if p.AuthorizationEnv != "" {
		auth = os.Getenv(p.AuthorizationEnv)
		if !validGraphBearer(auth) {
			return planFault("GRAPH_AUTH", "Use an environment variable containing Bearer authorization")
		}
	}
	if port := u.Port(); port != "" && strings.Contains(graphFetchBadPorts, " "+port+" ") {
		return graphFetchError("TypeError: fetch failed")
	}
	payload := struct {
		Gremlin string `json:"gremlin"`
		Aliases struct {
			G json.RawMessage `json:"g,omitempty"`
		} `json:"aliases"`
	}{Gremlin: graphUTF8(query)}
	payload.Aliases.G = p.Alias
	raw, err := jsJSON(payload)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.Origin+"/gremlin", bytes.NewReader(raw))
	if err != nil {
		return graphFetchError("TypeError: fetch failed")
	}
	req.GetBody = nil
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "*/*")
	req.Header.Set("Accept-Language", "*")
	req.Header.Set("Sec-Fetch-Mode", "cors")
	req.Header.Set("User-Agent", p.UserAgent)
	req.Header.Set("Accept-Encoding", "gzip, deflate")
	if u.Scheme == "https" {
		req.Header.Set("Accept-Encoding", "br, gzip, deflate")
	}
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return graphFetchError("TypeError: fetch failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return planFault("GRAPH_TARGET", fmt.Sprintf("Preparation request failed, HTTP %d; import stopped", resp.StatusCode))
	}
	body, err := graphReplyBody(ctx, resp)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var f *workflowFault
		if errors.As(err, &f) {
			return err
		}
		return graphFetchError("TypeError: terminated")
	}
	return confirmGraphResponse(body, expected, invalidJSON)
}

func validGraphBearer(v string) bool {
	token, ok := strings.CutPrefix(v, "Bearer ")
	if !ok || token == "" {
		return false
	}
	// Same whitespace set as ECMAScript's regular expression.
	return strings.IndexFunc(token, func(r rune) bool {
		return (r >= 9 && r <= 13) || r == ' ' || r == 0xa0 || r == 0x1680 || (r >= 0x2000 && r <= 0x200a) || r == 0x2028 || r == 0x2029 || r == 0x202f || r == 0x205f || r == 0x3000 || r == 0xfeff
	}) < 0
}

// Do not feed a response from a possible write to a second client.
func graphResponseDiagnostic(raw []byte) error {
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return graphFetchError("TypeError: Cannot read properties of null (reading 'status')")
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		if err.Error() == "unexpected end of JSON input" {
			return graphFetchError("SyntaxError: Unexpected end of JSON input")
		}
		return graphFetchError("SyntaxError: " + err.Error())
	}
	return unexpectedGraphReply()
}

func confirmGraphResponse(body []byte, expected string, invalidJSON func([]byte) error) error {
	var v any
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	if !json.Valid(body) || dec.Decode(&v) != nil || v == nil {
		if invalidJSON != nil {
			return invalidJSON(body)
		}
		return graphResponseDiagnostic(body)
	}
	root, _ := v.(map[string]any)
	status, _ := root["status"].(map[string]any)
	if c, ok := status["code"]; ok {
		n, ok := c.(json.Number)
		f, _ := strconv.ParseFloat(n.String(), 64)
		if !ok || f != 200 {
			return unexpectedGraphReply()
		}
	}
	result, _ := root["result"].(map[string]any)
	data, _ := result["data"].([]any)
	if len(data) != 1 || data[0] != expected {
		return unexpectedGraphReply()
	}
	return nil
}
