// Package qdranttest is an in-memory fake of the subset of the Qdrant REST API used by this
// service (brute-force cosine search). It reflects our reading of the API; it does not replace a
// test against a real Qdrant server.
package qdranttest

import (
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
)

type point struct {
	vector  []float32
	payload map[string]any
}

type collection struct {
	size   int
	points map[string]point
}

type Fake struct {
	*httptest.Server
	mu          sync.Mutex
	collections map[string]*collection
	Requests    []string // "METHOD path", for assertions
}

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
	if status/100 == 2 {
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "ok", "time": 0.001, "result": result})
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"status": map[string]any{"error": result}, "time": 0.001})
}

func (f *Fake) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Requests = append(f.Requests, r.Method+" "+r.URL.Path)

	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/") // collections/{name}/...
	if len(parts) < 2 || parts[0] != "collections" {
		reply(w, 404, "not found")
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
		if col == nil {
			reply(w, 404, "Not found: Collection `"+name+"` doesn't exist!")
			return
		}
		reply(w, 200, map[string]any{"config": map[string]any{"params": map[string]any{
			"vectors": map[string]any{"size": col.size, "distance": "Cosine"}}}})
	case rest == "" && r.Method == http.MethodPut:
		v, _ := body["vectors"].(map[string]any)
		size, _ := v["size"].(float64)
		if size <= 0 || v["distance"] != "Cosine" {
			reply(w, 400, "bad vectors config")
			return
		}
		f.collections[name] = &collection{size: int(size), points: map[string]point{}}
		reply(w, 200, true)
	case rest == "index" && r.Method == http.MethodPut:
		if col == nil {
			reply(w, 404, "collection missing")
			return
		}
		if body["field_name"] != "model" || body["field_schema"] != "keyword" {
			reply(w, 400, "unexpected index request")
			return
		}
		reply(w, 200, map[string]any{"operation_id": 1, "status": "completed"})
	case rest == "points" && r.Method == http.MethodPut:
		if col == nil {
			reply(w, 404, "collection missing")
			return
		}
		pts, _ := body["points"].([]any)
		for _, p := range pts {
			pm := p.(map[string]any)
			id, _ := pm["id"].(string)
			raw, _ := pm["vector"].([]any)
			if id == "" || len(raw) != col.size {
				reply(w, 400, "bad point: id empty or wrong vector size")
				return
			}
			vec := make([]float32, len(raw))
			for i, x := range raw {
				vec[i] = float32(x.(float64))
			}
			payload, _ := pm["payload"].(map[string]any)
			col.points[id] = point{vector: vec, payload: payload}
		}
		reply(w, 200, map[string]any{"operation_id": 2, "status": "completed"})
	case rest == "points/query" && r.Method == http.MethodPost:
		if col == nil {
			reply(w, 404, "collection missing")
			return
		}
		qraw, ok := body["query"].([]any)
		if !ok || len(qraw) != col.size {
			reply(w, 400, "query must be a vector of the collection's size")
			return
		}
		q := make([]float32, len(qraw))
		for i, x := range qraw {
			q[i] = float32(x.(float64))
		}
		limit := int(body["limit"].(float64))
		wantModel := ""
		if fl, ok := body["filter"].(map[string]any); ok {
			for _, c := range fl["must"].([]any) {
				cm := c.(map[string]any)
				if cm["key"] == "model" {
					wantModel, _ = cm["match"].(map[string]any)["value"].(string)
				}
			}
		}
		type scored struct {
			id    string
			score float64
			p     point
		}
		var all []scored
		for id, p := range col.points {
			if wantModel != "" && p.payload["model"] != wantModel {
				continue
			}
			all = append(all, scored{id, cosine(q, p.vector), p})
		}
		sort.Slice(all, func(i, j int) bool { return all[i].score > all[j].score })
		if len(all) > limit {
			all = all[:limit]
		}
		out := make([]map[string]any, 0, len(all))
		for _, s := range all {
			out = append(out, map[string]any{"id": s.id, "version": 1, "score": s.score, "payload": s.p.payload})
		}
		reply(w, 200, map[string]any{"points": out})
	default:
		reply(w, 404, "unsupported in fake: "+r.Method+" "+r.URL.Path)
	}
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
