// start is a start page: one HTML page of links with their icons inside,
// and three meters (used/total of the cluster's CPU cores and memory and
// of one disk).
//
// It reads a folder (-config, default /config) with links.json and the
// icon files it names, builds the page once and serves it from memory.
// The meters are at /api/stats: CPU and memory from the Kubernetes API
// (nodes and metrics.k8s.io, with the pod's service account), the disk
// with statfs. Without a service account or a disk they are left out.
package main

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	_ "embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"html/template"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

//go:embed page.html
var pageHTML string

// Config is links.json.
type Config struct {
	Title string `json:"title"`
	// Disk is a mounted path whose usage the third meter shows, with
	// DiskLabel next to it ("RAID").
	Disk      string  `json:"disk"`
	DiskLabel string  `json:"disk_label"`
	Groups    []Group `json:"groups"`
}

type Group struct {
	Name  string `json:"name"`
	Links []Link `json:"links"`
}

type Link struct {
	Name string `json:"name"`
	Href string `json:"href"`
	// Icon is a file in the config folder (svg, png, webp, jpg, gif).
	Icon string       `json:"icon"`
	Src  template.URL `json:"-"`
}

var mimes = map[string]string{".svg": "image/svg+xml", ".png": "image/png", ".webp": "image/webp", ".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".gif": "image/gif"}

// build reads the config folder and renders the page.
func build(dir string) ([]byte, *Config, error) {
	raw, err := os.ReadFile(filepath.Join(dir, "links.json"))
	if err != nil {
		return nil, nil, err
	}
	var cfg Config
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return nil, nil, fmt.Errorf("links.json: %w", err)
	}
	if cfg.Title == "" {
		cfg.Title = "Home"
	}
	for gi := range cfg.Groups {
		for li := range cfg.Groups[gi].Links {
			l := &cfg.Groups[gi].Links[li]
			mime := mimes[strings.ToLower(filepath.Ext(l.Icon))]
			if l.Icon == "" || mime == "" || l.Icon != filepath.Base(l.Icon) {
				return nil, nil, fmt.Errorf("%s: icon %q is not an image file name", l.Name, l.Icon)
			}
			b, err := os.ReadFile(filepath.Join(dir, l.Icon))
			if err != nil {
				return nil, nil, fmt.Errorf("%s: %w", l.Name, err)
			}
			l.Src = template.URL("data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(b))
		}
	}
	t, err := template.New("page").Parse(pageHTML)
	if err != nil {
		return nil, nil, err
	}
	var out bytes.Buffer
	if err := t.Execute(&out, &cfg); err != nil {
		return nil, nil, err
	}
	return out.Bytes(), &cfg, nil
}

// Stats is /api/stats; a meter that cannot be read is null.
type Stats struct {
	CPU  *Meter `json:"cpu"`
	Mem  *Meter `json:"memory"`
	Disk *Meter `json:"disk"`
}

// Meter is what is used of the total: cores for the CPU, bytes for memory
// and the disk.
type Meter struct {
	Percent float64 `json:"percent"`
	Used    float64 `json:"used"`
	Total   float64 `json:"total"`
}

// quantity parses a Kubernetes quantity ("7710574852n", "250m", "12",
// "31983892Ki") into its base unit (cores, bytes).
func quantity(s string) (float64, error) {
	units := []struct {
		suffix string
		factor float64
	}{
		{"Ki", 1 << 10}, {"Mi", 1 << 20}, {"Gi", 1 << 30}, {"Ti", 1 << 40}, {"Pi", 1 << 50},
		{"n", 1e-9}, {"u", 1e-6}, {"m", 1e-3}, {"k", 1e3}, {"M", 1e6}, {"G", 1e9}, {"T", 1e12}, {"P", 1e15},
	}
	for _, u := range units {
		if strings.HasSuffix(s, u.suffix) {
			v, err := strconv.ParseFloat(strings.TrimSuffix(s, u.suffix), 64)
			return v * u.factor, err
		}
	}
	return strconv.ParseFloat(s, 64)
}

const saDir = "/var/run/secrets/kubernetes.io/serviceaccount"

type kube struct {
	client *http.Client
	base   string
}

// newKube is the in-cluster API client; nil outside a cluster.
func newKube() *kube {
	host, port := os.Getenv("KUBERNETES_SERVICE_HOST"), os.Getenv("KUBERNETES_SERVICE_PORT")
	ca, err := os.ReadFile(saDir + "/ca.crt")
	if host == "" || err != nil {
		return nil
	}
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(ca)
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	return &kube{
		client: &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool}}},
		base:   "https://" + host + ":" + port,
	}
}

type nodeList struct {
	Items []struct {
		Metadata struct {
			Name string `json:"name"`
		} `json:"metadata"`
		Status struct {
			Capacity map[string]string `json:"capacity"`
		} `json:"status"`
		Usage map[string]string `json:"usage"`
	} `json:"items"`
}

func (k *kube) get(path string) (*nodeList, error) {
	token, err := os.ReadFile(saDir + "/token") // rotated: read every time
	if err != nil {
		return nil, err
	}
	req, _ := http.NewRequest("GET", k.base+path, nil)
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(token)))
	resp, err := k.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: %s", path, resp.Status)
	}
	var l nodeList
	return &l, json.NewDecoder(resp.Body).Decode(&l)
}

// cluster adds up what the nodes that report metrics use and have.
func (k *kube) cluster() (cpu, mem *Meter, err error) {
	nodes, err := k.get("/api/v1/nodes")
	if err != nil {
		return nil, nil, err
	}
	usage, err := k.get("/apis/metrics.k8s.io/v1beta1/nodes")
	if err != nil {
		return nil, nil, err
	}
	capacity := map[string]map[string]string{}
	for _, n := range nodes.Items {
		capacity[n.Metadata.Name] = n.Status.Capacity
	}
	var cpuUsed, cpuTotal, memUsed, memTotal float64
	for _, u := range usage.Items {
		c := capacity[u.Metadata.Name]
		if c == nil {
			continue
		}
		cu, e1 := quantity(u.Usage["cpu"])
		ct, e2 := quantity(c["cpu"])
		mu, e3 := quantity(u.Usage["memory"])
		mt, e4 := quantity(c["memory"])
		if err := errors.Join(e1, e2, e3, e4); err != nil {
			return nil, nil, err
		}
		cpuUsed, cpuTotal, memUsed, memTotal = cpuUsed+cu, cpuTotal+ct, memUsed+mu, memTotal+mt
	}
	if cpuTotal == 0 || memTotal == 0 {
		return nil, nil, errors.New("no node metrics")
	}
	return &Meter{Percent: 100 * cpuUsed / cpuTotal, Used: cpuUsed, Total: cpuTotal},
		&Meter{Percent: 100 * memUsed / memTotal, Used: memUsed, Total: memTotal}, nil
}

func disk(path string) (*Meter, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return nil, err
	}
	avail := float64(st.Bavail) * float64(st.Bsize)
	if st.Blocks == 0 {
		return nil, errors.New("empty filesystem")
	}
	// As df does: the total is what is used plus what users can still write
	// (without the blocks reserved for root).
	used := float64(st.Blocks-st.Bfree) * float64(st.Bsize)
	return &Meter{Percent: 100 * used / (used + avail), Used: used, Total: used + avail}, nil
}

// statsCache answers /api/stats, reading at most every ttl.
type statsCache struct {
	kube *kube
	disk string
	ttl  time.Duration

	mu   sync.Mutex
	at   time.Time
	last []byte
}

func (c *statsCache) get() []byte {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.last != nil && time.Since(c.at) < c.ttl {
		return c.last
	}
	var s Stats
	if c.kube != nil {
		cpu, mem, err := c.kube.cluster()
		if err != nil {
			log.Printf("cluster meters: %v", err)
		}
		s.CPU, s.Mem = cpu, mem
	}
	if c.disk != "" {
		d, err := disk(c.disk)
		if err != nil {
			log.Printf("disk meter: %v", err)
		}
		s.Disk = d
	}
	c.last, _ = json.Marshal(s)
	c.at = time.Now()
	return c.last
}

func main() {
	dir := flag.String("config", "/config", "folder with links.json and the icons")
	addr := flag.String("listen", ":8080", "address to listen on")
	flag.Parse()

	page, cfg, err := build(*dir)
	if err != nil {
		log.Fatal(err)
	}
	var zipped bytes.Buffer
	zw, _ := gzip.NewWriterLevel(&zipped, gzip.BestCompression)
	_, _ = zw.Write(page)
	_ = zw.Close()
	sum := sha256.Sum256(page)
	etag := `"` + hex.EncodeToString(sum[:8]) + `"`
	stats := &statsCache{kube: newKube(), disk: cfg.Disk, ttl: 5 * time.Second}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Type", "text/html; charset=utf-8")
		h.Set("Cache-Control", "no-cache") // revalidate: a 304 when nothing changed
		h.Set("ETag", etag)
		h.Set("Vary", "Accept-Encoding")
		h.Set("Content-Security-Policy", "default-src 'none'; img-src data:; style-src 'unsafe-inline'; script-src 'unsafe-inline'; connect-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("X-Content-Type-Options", "nosniff")
		if r.Header.Get("If-None-Match") == etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		if strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
			h.Set("Content-Encoding", "gzip")
			_, _ = w.Write(zipped.Bytes())
			return
		}
		_, _ = w.Write(page)
	})
	mux.HandleFunc("GET /api/stats", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(stats.get())
	})
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("ok\n")) })

	log.Printf("start: %d groups, page %d bytes (%d gzipped), listening on %s", len(cfg.Groups), len(page), zipped.Len(), *addr)
	srv := &http.Server{Addr: *addr, Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	log.Fatal(srv.ListenAndServe())
}
