package lab

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/rolloutlab/rolloutlab/internal/inventory"
)

// fakeMemcached speaks the memcached text protocol subset the lab uses.
func fakeMemcached(t *testing.T) (string, map[string]string) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	var mu sync.Mutex
	store := map[string]string{}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				r := bufio.NewReader(c)
				for {
					line, err := r.ReadString('\n')
					if err != nil {
						return
					}
					f := strings.Fields(line)
					if len(f) == 0 {
						continue
					}
					mu.Lock()
					switch f[0] {
					case "set":
						n, _ := strconv.Atoi(f[4])
						buf := make([]byte, n+2)
						_, _ = io_ReadFull(r, buf)
						store[f[1]] = string(buf[:n])
						fmt.Fprint(c, "STORED\r\n")
					case "get":
						if v, ok := store[f[1]]; ok {
							fmt.Fprintf(c, "VALUE %s 0 %d\r\n%s\r\n", f[1], len(v), v)
						}
						fmt.Fprint(c, "END\r\n")
					case "delete":
						if _, ok := store[f[1]]; ok {
							delete(store, f[1])
							fmt.Fprint(c, "DELETED\r\n")
						} else {
							fmt.Fprint(c, "NOT_FOUND\r\n")
						}
					case "lru_crawler":
						keys := make([]string, 0, len(store))
						for k := range store {
							keys = append(keys, k)
						}
						sort.Strings(keys)
						for _, k := range keys {
							fmt.Fprintf(c, "key=%s exp=-1 la=1 cas=1 fetch=no cls=1 size=60\n", url.QueryEscape(k))
						}
						fmt.Fprint(c, "END\r\n")
					default:
						fmt.Fprint(c, "ERROR\r\n")
					}
					mu.Unlock()
				}
			}(c)
		}
	}()
	return ln.Addr().String(), store
}

func io_ReadFull(r *bufio.Reader, buf []byte) (int, error) { return readFull(r, buf) }

// RL-FR-17: the Memcached driver stores, reads and invalidates by the contract's key pattern over
// the text protocol; keys that are not protocol tokens are refused.
func TestMemcachedSetGetInvalidate(t *testing.T) {
	addr, _ := fakeMemcached(t)
	m := newMemcachedAt(addr)
	ctx := context.Background()
	for k, v := range map[string]string{"catalog:1": `{"name":"a"}`, "catalog:2": "b", "catalog": "index", "other:1": "c", "catalog:2:meta": "d"} {
		if err := m.Set(ctx, k, v); err != nil {
			t.Fatal(err)
		}
	}
	if v, ok, err := m.Get(ctx, "catalog:1"); err != nil || !ok || v != `{"name":"a"}` {
		t.Fatalf("get %q %v %v", v, ok, err)
	}
	n, err := m.InvalidateMatching(ctx, KeyMatches("catalog", "catalog:{id}"))
	if err != nil || n != 3 {
		t.Fatalf("pattern invalidation deleted %d: %v", n, err)
	}
	if _, ok, _ := m.Get(ctx, "catalog:1"); ok {
		t.Fatal("invalidated key still present")
	}
	if _, ok, _ := m.Get(ctx, "catalog"); !ok {
		t.Fatal("the pattern does not cover the bare channel key")
	}
	n, err = m.InvalidateMatching(ctx, KeyMatches("catalog", ""))
	if err != nil || n != 1 {
		t.Fatalf("default invalidation deleted %d: %v", n, err)
	}
	if _, ok, _ := m.Get(ctx, "other:1"); !ok {
		t.Fatal("other channels are untouched")
	}
	if err := m.Set(ctx, "bad key", "x"); err == nil {
		t.Fatal("a key with whitespace must be refused")
	}
	if m.Engine() != EngineMemcached {
		t.Fatal("engine")
	}
}

// RL-FR-17: a memcached cache in the topology is driven by the lab (not UNKNOWN); the lab picks the
// cache engine it runs.
func TestBuildMemcachedEngine(t *testing.T) {
	inv := &inventory.Inventory{Infrastructure: []inventory.TopoService{
		{Name: "postgres", Role: "database", Image: "postgres:16-alpine"},
		{Name: "cache", Role: "cache", Image: "memcached:1.6-alpine"},
	}}
	m, notes, err := Build("lab-m", "p", inv, map[string]string{"postgres:16-alpine": "postgres@" + fakeDigest, "memcached:1.6-alpine": "m@" + fakeDigest}, 600)
	if err != nil {
		t.Fatal(err)
	}
	c, _ := (&Lab{Manifest: m}).Decl("cache")
	if c.Engine != EngineMemcached || c.Port != MemcachedPort || len(Unmodeled(notes)) != 0 {
		t.Fatalf("decl %+v notes %v", c, notes)
	}
	if err := m.Validate(); err != nil {
		t.Fatal(err)
	}
	l := &Lab{Instances: map[string]*Instance{"rl-x-cache": {Name: "rl-x-cache", Engine: EngineMemcached, Host: "rl-x-cache"}}}
	if e := NewCacheEngine(&execRuntime{}, l); e == nil || e.Engine() != EngineMemcached {
		t.Fatalf("engine %v", e)
	}
	l.Instances["rl-x-redis"] = &Instance{Name: "rl-x-redis", Engine: EngineRedis}
	if e := NewCacheEngine(&execRuntime{}, l); e.Engine() != EngineRedis {
		t.Fatalf("redis first: %v", e.Engine())
	}
	if NewCacheEngine(&execRuntime{}, &Lab{Instances: map[string]*Instance{}}) != nil {
		t.Fatal("no cache, no engine")
	}
}

// RL-FR-17: the contract key pattern's placeholder is the wildcard; without a pattern the default is
// the channel key plus "<channel>:*".
func TestKeyPatternGlobs(t *testing.T) {
	m := KeyMatches("catalog", "app/catalog:{sku}:v2")
	if len(m) != 1 || !m[0].Match("app/catalog:sku-1:v2") || m[0].Match("app/catalog:sku-1") || m[0].Match("catalog:sku-1:v2") {
		t.Fatalf("pattern matches %+v", m)
	}
	d := KeyMatches("catalog", "")
	if len(d) != 2 || !d[0].Match("catalog:1") || !d[1].Match("catalog") || d[1].Match("catalog2") || d[0].Match("catalogx:1") {
		t.Fatalf("default matches %+v", d)
	}
	if KeyFor("flags", "cfg:flag:{name}", "new-shipping") != "cfg:flag:new-shipping" || KeyFor("catalog", "", "1") != "catalog:1" {
		t.Fatal("KeyFor")
	}
	// Redis scans the pattern with its literal parts escaped.
	l := &Lab{Instances: map[string]*Instance{"rl-x-redis": {Name: "rl-x-redis", Engine: EngineRedis}}}
	rt := &execRuntime{out: map[string]string{"--scan": "app/catalog:1:v2\napp/catalog:1:v3\n", "DEL": "1"}}
	n, err := NewCache(rt, l).InvalidateMatching(context.Background(), m)
	if err != nil || n != 1 {
		t.Fatalf("redis invalidate %d %v", n, err)
	}
	var del []string
	for _, a := range rt.argvs {
		if strings.Contains(strings.Join(a, " "), "DEL") {
			del = a
		}
		if strings.Contains(strings.Join(a, " "), "--scan") && a[len(a)-1] != "app/catalog:*:v2" {
			t.Fatalf("scan pattern %v", a)
		}
	}
	if strings.Join(del[3:], ",") != "DEL,app/catalog:1:v2" {
		t.Fatalf("only keys matching the pattern are deleted: %v", del)
	}
}
