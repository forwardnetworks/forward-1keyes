package compositionroot

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/forwardnetworks/forward-1keyes/src/ports"
)

// Mode says what a client may send.
type Mode int

const (
	// ModeThousandEyes allows only GET.
	ModeThousandEyes Mode = iota + 1
	// ModeForwardRead allows GET and the NQE read, which is a POST.
	ModeForwardRead
	// ModeForwardApply also allows creating and updating checks.
	ModeForwardApply
	// ModeNotify allows one thing: a POST to exactly NotifyURL.
	ModeNotify
)

// TransportOptions configures NewTransport.
type TransportOptions struct {
	Base    http.RoundTripper // nil means http.DefaultTransport
	Mode    Mode
	Log     io.Writer // where debug lines go; nil means nowhere
	Debug   bool      // log method, path, status and duration
	Bodies  bool      // also log bodies, redacted
	Secrets []string  // removed from anything logged
	Now     func() time.Time
	// NotifyURL is the one URL ModeNotify may POST to. It is a secret.
	NotifyURL string
}

const maxLoggedBody = 4096

// Bodies over this size are not logged, so that redaction stays cheap.
const maxRedactedBody = 1 << 20

var (
	nqePath    = regexp.MustCompile(`^/api/nqe$`)
	createPath = regexp.MustCompile(`^/api/snapshots/[^/]+/checks$`)
	checkPath  = regexp.MustCompile(`^/api/snapshots/[^/]+/checks/[^/]+$`)
)

type transport struct{ opts TransportOptions }

// NewTransport wraps a RoundTripper: it refuses what the mode does not allow
// (never a DELETE, never a deactivate path, never a path outside the API), and
// logs calls without query strings, headers or, unless asked, bodies.
func NewTransport(opts TransportOptions) http.RoundTripper {
	if opts.Base == nil {
		opts.Base = http.DefaultTransport
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	return &transport{opts: opts}
}

func (t *transport) allow(req *http.Request) error {
	method, escaped := req.Method, req.URL.EscapedPath()
	if t.opts.Mode == ModeNotify {
		// The URL is a secret: a refusal never shows it.
		if method == http.MethodPost && t.opts.NotifyURL != "" && req.URL.String() == t.opts.NotifyURL {
			return nil
		}
		return fmt.Errorf("refusing a %s: the notification client only posts to the notification URL", method)
	}
	if method == http.MethodDelete {
		return errors.New("refusing a DELETE: the tool never deletes")
	}
	if strings.Contains(strings.ToLower(escaped), "deactivate") {
		return errors.New("refusing a deactivate request: the tool never deactivates")
	}
	switch t.opts.Mode {
	case ModeThousandEyes:
		if method != http.MethodGet {
			return fmt.Errorf("refusing %s to ThousandEyes: the tool only reads it", method)
		}
		return nil
	case ModeForwardRead, ModeForwardApply:
		if !ports.RequestPathAllowed(escaped) {
			// The path is left out: a URL meant for somewhere else can be a secret.
			return errors.New("refusing a request outside /api")
		}
		switch {
		case method == http.MethodGet:
			return nil
		case method == http.MethodPost && nqePath.MatchString(escaped):
			return nil // NQE is a read sent as a POST
		case t.opts.Mode == ModeForwardApply && method == http.MethodPost && createPath.MatchString(escaped):
			return nil
		case t.opts.Mode == ModeForwardApply && method == http.MethodPatch && checkPath.MatchString(escaped):
			return nil
		}
		return fmt.Errorf("refusing %s %s: not allowed in this mode", method, escaped)
	}
	return errors.New("transport has no mode")
}

func (t *transport) RoundTrip(req *http.Request) (*http.Response, error) {
	if err := t.allow(req); err != nil {
		if req.Body != nil {
			req.Body.Close()
		}
		return nil, err
	}
	logging := t.opts.Debug && t.opts.Log != nil
	if t.opts.Mode == ModeNotify {
		// Neither the URL nor the receiver's answer is logged.
		start := t.opts.Now()
		resp, err := t.opts.Base.RoundTrip(req)
		if logging {
			status := "error"
			if err == nil {
				status = fmt.Sprint(resp.StatusCode)
			}
			fmt.Fprintf(t.opts.Log, "POST (notification) %s %s\n", status, t.opts.Now().Sub(start).Round(time.Millisecond))
		}
		return resp, err
	}
	var reqBody []byte
	if logging && t.opts.Bodies && req.Body != nil {
		var err error
		reqBody, err = io.ReadAll(req.Body)
		req.Body.Close()
		if err != nil {
			fmt.Fprintln(t.opts.Log, "  request body: not logged (incomplete read)")
			return nil, err
		}
		req.Body = io.NopCloser(bytes.NewReader(reqBody))
	}
	var secrets []string
	if logging {
		secrets = slices.Clone(t.opts.Secrets)
		for key, values := range req.Header {
			if !strings.EqualFold(key, "Authorization") {
				continue
			}
			for _, auth := range values {
				secrets = append(secrets, auth)
				if fields := strings.Fields(auth); len(fields) == 2 {
					secrets = append(secrets, fields[1])
				}
			}
		}
	}
	start := t.opts.Now()
	resp, err := t.opts.Base.RoundTrip(req)
	took := t.opts.Now().Sub(start).Round(time.Millisecond)
	if !logging {
		return resp, err
	}
	status := "error"
	if err == nil {
		status = fmt.Sprint(resp.StatusCode)
	}
	fmt.Fprintf(t.opts.Log, "%s %s %s %s\n", req.Method, ports.Redact(req.URL.Path, secrets), status, took)
	if t.opts.Bodies {
		t.logBody("request body", reqBody, secrets)
		switch {
		case strings.HasSuffix(req.URL.Path, "/path-vis"):
			// Nothing from these results is printed but parsed IP addresses.
			fmt.Fprintln(t.opts.Log, "  response body: not logged for path visualization")
		case err == nil && resp.Body != nil:
			body, readErr := io.ReadAll(resp.Body)
			resp.Body.Close()
			var replay io.Reader = bytes.NewReader(body)
			if readErr != nil {
				replay = io.MultiReader(replay, bodyReadError{readErr})
				fmt.Fprintln(t.opts.Log, "  response body: not logged (incomplete read)")
			} else {
				t.logBody("response body", body, secrets)
			}
			resp.Body = io.NopCloser(replay)
		}
	}
	return resp, err
}

type bodyReadError struct{ err error }

func (e bodyReadError) Read([]byte) (int, error) { return 0, e.err }

func (t *transport) logBody(label string, body []byte, secrets []string) {
	if len(body) == 0 {
		return
	}
	// A body this large is not worth logging, and redacting it costs several times
	// its size. Cutting it first is not safe: redaction shortens the text, so a
	// cut input can leave part of a secret inside the part that is shown.
	if len(body) > maxRedactedBody {
		fmt.Fprintf(t.opts.Log, "  %s: not logged (%d bytes)\n", label, len(body))
		return
	}
	// Redact the whole body before cutting it: a cut first would leave part of
	// a secret that straddles it, which no longer matches anything to remove.
	text := ports.Redact(string(body), secrets)
	if len(text) > maxLoggedBody {
		text = text[:maxLoggedBody]
	}
	fmt.Fprintf(t.opts.Log, "  %s: %s\n", label, text)
}
