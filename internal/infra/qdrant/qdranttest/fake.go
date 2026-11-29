// Package qdranttest is an in-memory fake of the subset of the Qdrant REST API used by this
// service (brute-force cosine search). It reflects our reading of the API; it does not replace a
// test against a real Qdrant server.
package qdranttest

import (
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
)

const (
	keyStatus  = "status"
	keyPoints  = "points"
	keyModel   = "model"
	keyOwner   = "owner"
	keyVectors = "vectors"
	keyVector  = "vector"
	keyOpID    = "operation_id"
	opUpsert   = 2 // operation id reported for point upserts
	keyPayload = "payload"
	statusDone = "completed"
	fakeTime   = 0.001 // the "time" field of every reply
)

type point struct {
	vector  []float32
	payload map[string]any
}

type collection struct {
	size   int
	points map[string]point
}

// Fake is an in-memory Qdrant server. Requests is recorded for assertions.
type Fake struct {
	*httptest.Server

	mu          sync.Mutex
	collections map[string]*collection
	Requests    []string // "METHOD path", for assertions
}

// New starts a fake server; callers must Close it.
func New() *Fake {
	f := &Fake{collections: map[string]*collection{}}
	f.Server = httptest.NewServer(http.HandlerFunc(f.serve))
	return f
}

// Points returns the number of points in a collection.
func (f *Fake) Points(name string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	if c := f.collections[name]; c != nil {
		return len(c.points)
	}
	return 0
}

func reply(w http.ResponseWriter, status int, result any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if status >= http.StatusOK && status < http.StatusMultipleChoices {
		_ = json.NewEncoder(w).Encode(map[string]any{keyStatus: "ok", "time": fakeTime, "result": result})
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{keyStatus: map[string]any{"error": result}, "time": fakeTime})
}

func (f *Fake) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Requests = append(f.Requests, r.Method+" "+r.URL.Path)

	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/") // collections/{name}/...
	if len(parts) < 2 || parts[0] != "collections" {
		reply(w, http.StatusNotFound, "not found")
		return
	}
	name, rest := parts[1], strings.Join(parts[2:], "/")
	col := f.collections[name]

	var body map[string]any
	if r.Body != nil && r.Method != http.MethodGet {
		_ = json.NewDecoder(r.Body).Decode(&body)
	}

	switch {
	case rest == "" && r.Method == http.MethodGet:
		f.getCollection(w, name, col)
	case rest == "" && r.Method == http.MethodPut:
		f.createCollection(w, name, body)
	case rest == "index" && r.Method == http.MethodPut:
		createIndex(w, col, body)
	case rest == keyPoints && r.Method == http.MethodPut:
		upsertPoints(w, col, body)
	case rest == keyPoints && r.Method == http.MethodPost:
		retrievePoints(w, col, body)
	case rest == keyPoints+"/query" && r.Method == http.MethodPost:
		queryPoints(w, col, body)
	default:
		reply(w, http.StatusNotFound, "unsupported in fake: "+r.Method+" "+r.URL.Path)
	}
}

func (f *Fake) getCollection(w http.ResponseWriter, name string, col *collection) {
	if col == nil {
		reply(w, http.StatusNotFound, "Not found: Collection `"+name+"` doesn't exist!")
		return
	}
	reply(w, http.StatusOK, map[string]any{"config": map[string]any{"params": map[string]any{
		keyVectors: map[string]any{"size": col.size, "distance": "Cosine"}}}})
}

func (f *Fake) createCollection(w http.ResponseWriter, name string, body map[string]any) {
	v, _ := body[keyVectors].(map[string]any)
	size, _ := v["size"].(float64)
	if size <= 0 || v["distance"] != "Cosine" {
		reply(w, http.StatusBadRequest, "bad vectors config")
		return
	}
	f.collections[name] = &collection{size: int(size), points: map[string]point{}}
	reply(w, http.StatusOK, true)
}

func createIndex(w http.ResponseWriter, col *collection, body map[string]any) {
	if col == nil {
		reply(w, http.StatusNotFound, "collection missing")
		return
	}
	schema, _ := body["field_schema"].(map[string]any)
	model := body["field_name"] == keyModel && body["field_schema"] == "keyword"
	owner := body["field_name"] == keyOwner && schema["type"] == "keyword" && schema["is_tenant"] == true
	if !model && !owner {
		reply(w, http.StatusBadRequest, "unexpected index request")
		return
	}
	reply(w, http.StatusOK, map[string]any{keyOpID: 1, keyStatus: statusDone})
}

func upsertPoints(w http.ResponseWriter, col *collection, body map[string]any) {
	if col == nil {
		reply(w, http.StatusNotFound, "collection missing")
		return
	}
	pts, _ := body[keyPoints].([]any)
	for _, p := range pts {
		pm, _ := p.(map[string]any)
		id, _ := pm["id"].(string)
		vec, ok := toVector(pm["vector"])
		if id == "" || !ok || len(vec) != col.size {
			reply(w, http.StatusBadRequest, "bad point: id empty or wrong vector size")
			return
		}
		payload, _ := pm[keyPayload].(map[string]any)
		col.points[id] = point{vector: vec, payload: payload}
	}
	reply(w, http.StatusOK, map[string]any{keyOpID: opUpsert, keyStatus: statusDone})
}

func queryPoints(w http.ResponseWriter, col *collection, body map[string]any) {
	if col == nil {
		reply(w, http.StatusNotFound, "collection missing")
		return
	}
	q, ok := toVector(body["query"])
	if !ok {
		q, ok = recommendVector(col, body["query"]) // {"recommend": {"positive": [ids]}}
	}
	if !ok || len(q) != col.size {
		reply(w, http.StatusBadRequest, "query must be a vector of the collection's size or a recommend query")
		return
	}
	limit, _ := body["limit"].(float64)
	hits := search(col, q, mustMatch(body), excludedIDs(body), int(limit))
	out := make([]map[string]any, 0, len(hits))
	for _, h := range hits {
		out = append(out, map[string]any{"id": h.id, "version": 1, "score": h.score, keyPayload: h.p.payload})
	}
	reply(w, http.StatusOK, map[string]any{keyPoints: out})
}

// recommendVector averages the stored vectors of the positive examples (strategy average_vector).
func recommendVector(col *collection, query any) ([]float32, bool) {
	rec, _ := query.(map[string]any)["recommend"].(map[string]any)
	pos, _ := rec["positive"].([]any)
	var sum []float32
	n := 0
	for _, p := range pos {
		id, _ := p.(string)
		pt, found := col.points[id]
		if !found {
			continue
		}
		if sum == nil {
			sum = make([]float32, len(pt.vector))
		}
		for i, x := range pt.vector {
			sum[i] += x
		}
		n++
	}
	return sum, n > 0
}

// retrievePoints answers POST /points: the stored vectors of the given IDs (unknown IDs are skipped).
func retrievePoints(w http.ResponseWriter, col *collection, body map[string]any) {
	if col == nil {
		reply(w, http.StatusNotFound, "collection missing")
		return
	}
	ids, _ := body["ids"].([]any)
	out := make([]map[string]any, 0, len(ids))
	for _, raw := range ids {
		id, _ := raw.(string)
		if p, found := col.points[id]; found {
			out = append(out, map[string]any{"id": id, keyVector: p.vector})
		}
	}
	reply(w, http.StatusOK, out)
}

// excludedIDs extracts the IDs of a `must_not: [{has_id: [...]}]` condition.
func excludedIDs(body map[string]any) map[string]bool {
	fl, _ := body["filter"].(map[string]any)
	mustNot, _ := fl["must_not"].([]any)
	out := map[string]bool{}
	for _, c := range mustNot {
		cm, _ := c.(map[string]any)
		ids, _ := cm["has_id"].([]any)
		for _, id := range ids {
			if s, isStr := id.(string); isStr {
				out[s] = true
			}
		}
	}
	return out
}

// mustMatch extracts the `must: [{key, match: {value}}]` conditions as payload key -> required value.
func mustMatch(body map[string]any) map[string]string {
	fl, _ := body["filter"].(map[string]any)
	must, _ := fl["must"].([]any)
	out := map[string]string{}
	for _, c := range must {
		cm, _ := c.(map[string]any)
		key, _ := cm["key"].(string)
		match, _ := cm["match"].(map[string]any)
		if v, ok := match["value"].(string); ok && key != "" {
			out[key] = v
		}
	}
	return out
}

type scored struct {
	id    string
	score float64
	p     point
}

func search(col *collection, q []float32, want map[string]string, exclude map[string]bool, limit int) []scored {
	var all []scored
	for id, p := range col.points {
		if exclude[id] || !matches(p.payload, want) {
			continue
		}
		all = append(all, scored{id, cosine(q, p.vector), p})
	}
	slices.SortFunc(all, func(a, b scored) int {
		switch {
		case a.score > b.score:
			return -1
		case a.score < b.score:
			return 1
		default:
			return 0
		}
	})
	if len(all) > limit {
		all = all[:limit]
	}
	return all
}

func matches(payload map[string]any, want map[string]string) bool {
	for k, v := range want {
		if payload[k] != v {
			return false
		}
	}
	return true
}

// toVector converts a decoded JSON array of numbers into a float32 vector.
func toVector(v any) ([]float32, bool) {
	raw, ok := v.([]any)
	if !ok {
		return nil, false
	}
	vec := make([]float32, len(raw))
	for i, x := range raw {
		f, isNum := x.(float64)
		if !isNum {
			return nil, false
		}
		vec[i] = float32(f)
	}
	return vec, true
}

func cosine(a, b []float32) float64 {
	var dot, na, nb float64
	for i := range a {
		dot += float64(a[i]) * float64(b[i])
		na += float64(a[i]) * float64(a[i])
		nb += float64(b[i]) * float64(b[i])
	}
	if na == 0 || nb == 0 {
		return 0
	}
	return dot / (math.Sqrt(na) * math.Sqrt(nb))
}
