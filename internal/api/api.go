// Package api exposes the wholesale service over HTTP.
package api

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/ccchimi/storefront-api/internal/money"
	"github.com/ccchimi/storefront-api/internal/wholesale"
)

const maxBody = 256 << 10

//go:embed openapi.yaml
var contract []byte

// API translates between HTTP and the service.
type API struct {
	svc      *wholesale.Service
	log      *slog.Logger
	duration *prometheus.HistogramVec
}

// New returns the API and registers its metrics.
func New(svc *wholesale.Service, log *slog.Logger, reg prometheus.Registerer) *API {
	a := &API{svc: svc, log: log, duration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name: "http_request_duration_seconds",
		Help: "Time to answer a request, by route and status.",
	}, []string{"route", "status"})}
	reg.MustRegister(a.duration)
	return a
}

type (
	public  func(w http.ResponseWriter, r *http.Request) error
	private func(w http.ResponseWriter, r *http.Request, actor wholesale.Actor) error
)

type route struct {
	pattern string
	handler http.HandlerFunc
}

func (a *API) routes() []route {
	return []route{
		{"GET /health/live", a.public(func(w http.ResponseWriter, _ *http.Request) error {
			return send(w, http.StatusOK, map[string]string{"status": "ok"})
		})},
		{"GET /health/ready", a.public(a.ready)},
		{"GET /openapi.yaml", a.public(func(w http.ResponseWriter, _ *http.Request) error {
			w.Header().Set("Content-Type", "application/yaml")
			_, err := w.Write(contract)
			return err
		})},

		{"POST /v2/sessions", a.public(a.login)},
		{"DELETE /v2/sessions/current", a.private(a.logout)},
		{"GET /v2/me", a.private(func(w http.ResponseWriter, _ *http.Request, actor wholesale.Actor) error {
			return send(w, http.StatusOK, actor)
		})},

		{"GET /v2/catalog", a.private(a.catalog)},

		{"POST /v2/orders", a.private(a.createOrder)},
		{"GET /v2/orders", a.private(a.listOrders)},
		{"GET /v2/orders/{id}", a.private(a.getOrder)},
		{"PUT /v2/orders/{id}/lines", a.private(a.replaceLines)},
		{"POST /v2/orders/{id}/submit", a.private(a.submit)},
		{"POST /v2/orders/{id}/cancel", a.private(a.cancel)},
		{"POST /v2/orders/{id}/approve", a.private(a.decide(true))},
		{"POST /v2/orders/{id}/reject", a.private(a.decide(false))},
		{"POST /v2/orders/{id}/close", a.private(a.closeOrder)},
		{"POST /v2/orders/{id}/shipments", a.private(a.ship)},
		{"POST /v2/orders/{id}/returns", a.private(a.takeBack)},

		{"GET /v2/accounts", a.private(a.listAccounts)},
		{"POST /v2/accounts", a.private(a.createAccount)},
		{"GET /v2/accounts/{id}", a.private(a.getAccount)},
		{"PUT /v2/accounts/{id}/credit", a.private(a.setCredit)},
		{"GET /v2/accounts/{id}/statement", a.private(a.statement)},
		{"POST /v2/accounts/{id}/payments", a.private(a.pay)},

		{"GET /v2/stock", a.private(a.stock)},
		{"POST /v2/stock/receipts", a.private(a.receive)},

		{"PUT /v2/price-lists/{code}/prices/{sku}", a.private(a.setPrice)},
		{"POST /v2/users", a.private(a.createUser)},
	}
}

// Handler returns the whole API.
func (a *API) Handler() http.Handler {
	mux := http.NewServeMux()
	for _, r := range a.routes() {
		mux.HandleFunc(r.pattern, r.handler)
	}
	return a.observe(mux)
}

// observe logs, measures and limits every request, and turns panics into 500s.
func (a *API) observe(mux *http.ServeMux) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &recorder{ResponseWriter: w, status: http.StatusOK}
		// The pattern, not the path: paths have IDs and would create endless series.
		_, pattern := mux.Handler(r)
		if pattern == "" {
			pattern = "unmatched"
		}
		defer func() {
			if v := recover(); v != nil {
				a.log.Error("panic", "value", v, "route", pattern)
				if !rec.wrote {
					a.fail(rec, errors.New("panic"))
				}
			}
			elapsed := time.Since(start)
			a.duration.WithLabelValues(pattern, strconv.Itoa(rec.status)).Observe(elapsed.Seconds())
			a.log.Info("request", "route", pattern, "status", rec.status, "ms", elapsed.Milliseconds())
		}()
		r.Body = http.MaxBytesReader(rec, r.Body, maxBody)
		mux.ServeHTTP(rec, r)
	})
}

type recorder struct {
	http.ResponseWriter
	status int
	wrote  bool
}

func (r *recorder) WriteHeader(status int) {
	if !r.wrote {
		r.status, r.wrote = status, true
	}
	r.ResponseWriter.WriteHeader(status)
}

func (r *recorder) Write(b []byte) (int, error) {
	r.wrote = true
	return r.ResponseWriter.Write(b)
}

func (a *API) public(h public) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if err := h(w, r); err != nil {
			a.fail(w, err)
		}
	}
}

func (a *API) private(h private) http.HandlerFunc {
	return a.public(func(w http.ResponseWriter, r *http.Request) error {
		token, err := bearer(r)
		if err != nil {
			return err
		}
		actor, err := a.svc.Authenticate(r.Context(), token)
		if err != nil {
			return err
		}
		return h(w, r, actor)
	})
}

func bearer(r *http.Request) (string, error) {
	scheme, token, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	if !strings.EqualFold(scheme, "Bearer") || token == "" {
		return "", &wholesale.Error{Kind: wholesale.Unauthenticated, Code: "missing_token", Message: "Send the token as Authorization: Bearer <token>"}
	}
	return token, nil
}

// problem follows RFC 9457.
type problem struct {
	Title   string            `json:"title"`
	Status  int               `json:"status"`
	Code    string            `json:"code"`
	Fields  map[string]string `json:"fields,omitempty"`
	Details any               `json:"details,omitempty"`
}

var statusOf = map[wholesale.Kind]int{
	wholesale.Invalid:         http.StatusBadRequest,
	wholesale.Unauthenticated: http.StatusUnauthorized,
	wholesale.Forbidden:       http.StatusForbidden,
	wholesale.NotFound:        http.StatusNotFound,
	wholesale.Conflict:        http.StatusConflict,
	wholesale.Unprocessable:   http.StatusUnprocessableEntity,
	wholesale.Throttled:       http.StatusTooManyRequests,
}

func (a *API) fail(w http.ResponseWriter, err error) {
	// PostgreSQL can't store null bytes or invalid UTF-8, wherever they come from.
	if pg := (*pgconn.PgError)(nil); errors.As(err, &pg) && (pg.Code == "22021" || pg.Code == "22P05") {
		err = bad("text", "must be valid UTF-8 without null characters")
	}
	p := problem{Title: "Something went wrong on our side", Status: http.StatusInternalServerError, Code: "internal"}
	if e := (*wholesale.Error)(nil); errors.As(err, &e) {
		p = problem{e.Message, statusOf[e.Kind], e.Code, e.Fields, e.Details}
	} else if !errors.Is(err, context.Canceled) {
		a.log.Error("request failed", "err", err)
	}
	if p.Status == http.StatusUnauthorized {
		w.Header().Set("WWW-Authenticate", "Bearer")
	}
	body, _ := json.Marshal(p)
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(p.Status)
	_, _ = w.Write(body)
}

func send(w http.ResponseWriter, status int, v any) error {
	body, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return sendRaw(w, status, body)
}

func sendRaw(w http.ResponseWriter, status int, body []byte) error {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(body) // the client hung up; there's nobody left to tell
	return nil
}

func reply(w http.ResponseWriter, res wholesale.Reply, err error) error {
	if err != nil {
		return err
	}
	if res.Replayed {
		w.Header().Set("Idempotent-Replayed", "true")
	}
	return sendRaw(w, res.Status, res.Body)
}

func result[T any](w http.ResponseWriter, v T, err error) error {
	if err != nil {
		return err
	}
	return send(w, http.StatusOK, v)
}

func list[T any](w http.ResponseWriter, items []T, err error) error {
	if err != nil {
		return err
	}
	if items == nil {
		items = []T{}
	}
	return send(w, http.StatusOK, map[string]any{"items": items})
}

func bad(field, message string) error {
	return &wholesale.Error{Kind: wholesale.Invalid, Code: "validation_failed", Message: "The request has invalid fields", Fields: map[string]string{field: message}}
}

// read decodes the body and identifies the request, for idempotency. Unknown
// fields are refused: a typo in "restock" shouldn't silently mean false.
func read(r *http.Request, into any) (wholesale.Request, error) {
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		return wholesale.Request{}, bad("body", fmt.Sprintf("must have up to %d KB", maxBody>>10))
	}
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(into); err != nil {
		if e := (*json.UnmarshalTypeError)(nil); errors.As(err, &e) && e.Field != "" {
			return wholesale.Request{}, bad(e.Field, "must be of type "+e.Type.String())
		}
		if errors.Is(err, money.ErrFormat) {
			return wholesale.Request{}, bad("body", "amounts "+err.Error())
		}
		return wholesale.Request{}, bad("body", "must be a JSON object with the documented fields")
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return wholesale.Request{}, bad("body", "must be a single JSON object")
	}
	sum := sha256.Sum256(append([]byte(r.Method+" "+r.URL.Path+"\n"), raw...))
	return wholesale.Request{Key: r.Header.Get("Idempotency-Key"), Fingerprint: hex.EncodeToString(sum[:])}, nil
}

func pathID(r *http.Request) (int64, error) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id < 1 {
		return 0, bad("id", "must be a positive integer")
	}
	return id, nil
}

func queryInt(r *http.Request, name string, fallback, most int64) (int64, error) {
	raw := r.URL.Query().Get(name)
	if raw == "" {
		return fallback, nil
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || n < 1 || n > most {
		return 0, bad(name, fmt.Sprintf("must be between 1 and %d", most))
	}
	return n, nil
}

// page reads the cursor and the size of a list ordered from new to old.
func page(r *http.Request) (before int64, limit int, err error) {
	if before, err = queryInt(r, "before", math.MaxInt64, math.MaxInt64); err != nil {
		return 0, 0, err
	}
	n, err := queryInt(r, "limit", 25, 100)
	return before, int(n), err
}
