package redis

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"path"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/driver"
	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/database/internal/model"
)

// miniRedisServer is a lightweight in-process RESP2 server for end-to-end tests.
type miniRedisServer struct {
	ln                 net.Listener
	mu                 sync.Mutex
	dbs                map[int]*miniRedisDB
	username           string
	password           string
	disableMemoryUsage bool
	disableKeepTTL     bool
	failPTTL           bool
	closed             bool
	conns              map[net.Conn]struct{}
	wg                 sync.WaitGroup
}

type miniRedisDB struct {
	strings map[string]string
	hashes  map[string]map[string]string
	lists   map[string][]string
	sets    map[string]map[string]struct{}
	zsets   map[string]map[string]float64
	streams map[string][]miniStreamEntry
	expires map[string]time.Time
}

type miniStreamEntry struct {
	id     string
	fields map[string]string
}

func newMiniRedisDB() *miniRedisDB {
	return &miniRedisDB{
		strings: make(map[string]string),
		hashes:  make(map[string]map[string]string),
		lists:   make(map[string][]string),
		sets:    make(map[string]map[string]struct{}),
		zsets:   make(map[string]map[string]float64),
		streams: make(map[string][]miniStreamEntry),
		expires: make(map[string]time.Time),
	}
}

func startMiniRedisServer(t *testing.T) *miniRedisServer {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen mini redis: %v", err)
	}
	s := &miniRedisServer{
		ln:    ln,
		dbs:   map[int]*miniRedisDB{0: newMiniRedisDB()},
		conns: make(map[net.Conn]struct{}),
	}
	s.wg.Add(1)
	go s.acceptLoop()
	t.Cleanup(func() { s.Close() })
	return s
}

func (s *miniRedisServer) hostPort() (string, int) {
	h, pStr, _ := net.SplitHostPort(s.ln.Addr().String())
	p, _ := strconv.Atoi(pStr)
	return h, p
}

func (s *miniRedisServer) db(idx int) *miniRedisDB {
	d, ok := s.dbs[idx]
	if !ok {
		d = newMiniRedisDB()
		s.dbs[idx] = d
	}
	return d
}

func (s *miniRedisServer) Close() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	_ = s.ln.Close()
	for c := range s.conns {
		_ = c.Close()
	}
	s.mu.Unlock()
	s.wg.Wait()
}

func (s *miniRedisServer) acceptLoop() {
	defer s.wg.Done()
	for {
		conn, err := s.ln.Accept()
		if err != nil {
			return
		}
		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			_ = conn.Close()
			return
		}
		s.conns[conn] = struct{}{}
		s.mu.Unlock()

		s.wg.Add(1)
		go func(c net.Conn) {
			defer s.wg.Done()
			defer func() {
				s.mu.Lock()
				delete(s.conns, c)
				s.mu.Unlock()
				_ = c.Close()
			}()
			s.serveConn(c)
		}(conn)
	}
}

func (s *miniRedisServer) serveConn(c net.Conn) {
	r := bufio.NewReader(c)
	w := bufio.NewWriter(c)
	curDB := 0
	authed := s.password == ""

	for {
		args, err := readRESPCommand(r)
		if err != nil {
			return
		}
		if len(args) == 0 {
			continue
		}
		cmd := strings.ToUpper(args[0])

		// Handle HELLO (return error so go-redis falls back cleanly to RESP2).
		if cmd == "HELLO" {
			writeRESPError(w, "ERR unknown command 'HELLO'")
			_ = w.Flush()
			continue
		}
		if cmd == "AUTH" {
			s.mu.Lock()
			reqUser, reqPass := s.username, s.password
			s.mu.Unlock()
			ok := false
			if len(args) == 2 && reqUser == "" && args[1] == reqPass {
				ok = true
			} else if len(args) == 3 && (reqUser == "" || args[1] == reqUser) && args[2] == reqPass {
				ok = true
			}
			if ok {
				authed = true
				writeRESPSimple(w, "OK")
			} else {
				writeRESPError(w, "WRONGPASS invalid username-password pair")
			}
			_ = w.Flush()
			continue
		}
		if cmd == "QUIT" {
			writeRESPSimple(w, "OK")
			_ = w.Flush()
			return
		}
		if !authed {
			writeRESPError(w, "NOAUTH Authentication required.")
			_ = w.Flush()
			continue
		}

		s.handleCommand(w, &curDB, cmd, args)
		_ = w.Flush()
	}
}

func (s *miniRedisServer) handleCommand(w *bufio.Writer, curDB *int, cmd string, args []string) {
	s.mu.Lock()
	defer s.mu.Unlock()

	d := s.db(*curDB)
	purgeExpired := func(key string) {
		if exp, ok := d.expires[key]; ok && time.Now().After(exp) {
			deleteKeyFromDB(d, key)
		}
	}

	switch cmd {
	case "PING":
		if len(args) >= 2 {
			writeRESPBulk(w, args[1])
		} else {
			writeRESPSimple(w, "PONG")
		}
	case "ECHO":
		if len(args) >= 2 {
			writeRESPBulk(w, args[1])
		} else {
			writeRESPError(w, "ERR wrong number of arguments")
		}
	case "SELECT":
		if len(args) < 2 {
			writeRESPError(w, "ERR wrong number of arguments")
			return
		}
		idx, err := strconv.Atoi(args[1])
		if err != nil || idx < 0 || idx > 15 {
			writeRESPError(w, "ERR DB index is out of range")
			return
		}
		*curDB = idx
		_ = s.db(idx)
		writeRESPSimple(w, "OK")
	case "DBSIZE":
		writeRESPInt(w, int64(len(allKeysInDB(d))))
	case "INFO":
		section := ""
		if len(args) >= 2 {
			section = strings.ToLower(args[1])
		}
		var b strings.Builder
		if section == "" || section == "server" {
			b.WriteString("# Server\r\nredis_version:7.2.5\r\n")
		}
		if section == "" || section == "keyspace" {
			b.WriteString("# Keyspace\r\n")
			idxs := make([]int, 0, len(s.dbs))
			for idx := range s.dbs {
				idxs = append(idxs, idx)
			}
			sort.Ints(idxs)
			for _, idx := range idxs {
				dbi := s.dbs[idx]
				ks := allKeysInDB(dbi)
				if len(ks) > 0 {
					fmt.Fprintf(&b, "db%d:keys=%d,expires=%d,avg_ttl=0\r\n", idx, len(ks), len(dbi.expires))
				}
			}
		}
		writeRESPBulk(w, b.String())
	case "SCAN":
		cursor, _ := strconv.Atoi(args[1])
		pattern := "*"
		count := 10
		for i := 2; i+1 < len(args); i += 2 {
			switch strings.ToUpper(args[i]) {
			case "MATCH":
				pattern = args[i+1]
			case "COUNT":
				if c, err := strconv.Atoi(args[i+1]); err == nil && c > 0 {
					count = c
				}
			}
		}
		all := allKeysInDB(d)
		var matched []string
		for _, k := range all {
			if ok, _ := path.Match(pattern, k); ok || pattern == "*" {
				matched = append(matched, k)
			}
		}
		if cursor >= len(matched) {
			writeRESPScan(w, "0", nil)
			return
		}
		end := cursor + count
		nextCur := end
		if end >= len(matched) {
			end = len(matched)
			nextCur = 0
		}
		writeRESPScan(w, strconv.Itoa(nextCur), matched[cursor:end])
	case "TYPE":
		key := args[1]
		purgeExpired(key)
		writeRESPSimple(w, keyTypeInDB(d, key))
	case "TTL":
		key := args[1]
		purgeExpired(key)
		if keyTypeInDB(d, key) == "none" {
			writeRESPInt(w, -2)
			return
		}
		exp, ok := d.expires[key]
		if !ok {
			writeRESPInt(w, -1)
			return
		}
		rem := int64(time.Until(exp).Seconds())
		if rem < 0 {
			rem = 0
		}
		writeRESPInt(w, rem)
	case "PTTL":
		if s.failPTTL {
			writeRESPError(w, "ERR simulated PTTL failure")
			return
		}
		key := args[1]
		purgeExpired(key)
		if keyTypeInDB(d, key) == "none" {
			writeRESPInt(w, -2)
			return
		}
		exp, ok := d.expires[key]
		if !ok {
			writeRESPInt(w, -1)
			return
		}
		rem := time.Until(exp).Milliseconds()
		if rem < 0 {
			rem = 0
		}
		writeRESPInt(w, rem)
	case "EXPIRE":
		key := args[1]
		secs, _ := strconv.ParseInt(args[2], 10, 64)
		if keyTypeInDB(d, key) == "none" {
			writeRESPInt(w, 0)
			return
		}
		d.expires[key] = time.Now().Add(time.Duration(secs) * time.Second)
		writeRESPInt(w, 1)
	case "PERSIST":
		key := args[1]
		if _, ok := d.expires[key]; ok {
			delete(d.expires, key)
			writeRESPInt(w, 1)
			return
		}
		writeRESPInt(w, 0)
	case "MEMORY":
		if s.disableMemoryUsage {
			writeRESPError(w, "ERR unknown command 'MEMORY'")
			return
		}
		if len(args) >= 3 && strings.EqualFold(args[1], "USAGE") {
			key := args[2]
			if keyTypeInDB(d, key) == "none" {
				writeRESPNull(w)
				return
			}
			writeRESPInt(w, int64(64+len(key)*2))
			return
		}
		writeRESPError(w, "ERR unsupported MEMORY subcommand")
	case "GET":
		key := args[1]
		purgeExpired(key)
		if v, ok := d.strings[key]; ok {
			writeRESPBulk(w, v)
		} else {
			writeRESPNull(w)
		}
	case "MGET":
		fmt.Fprintf(w, "*%d\r\n", len(args)-1)
		for _, k := range args[1:] {
			purgeExpired(k)
			if v, ok := d.strings[k]; ok {
				writeRESPBulk(w, v)
			} else {
				writeRESPNull(w)
			}
		}
	case "SET":
		key, val := args[1], args[2]
		keepTTL := false
		for i := 3; i < len(args); i++ {
			if strings.EqualFold(args[i], "KEEPTTL") {
				if s.disableKeepTTL {
					writeRESPError(w, "ERR syntax error")
					return
				}
				keepTTL = true
			}
		}
		prevExp, hadExp := d.expires[key]
		deleteKeyFromDB(d, key)
		d.strings[key] = val
		if keepTTL && hadExp {
			d.expires[key] = prevExp
		}
		for i := 3; i+1 < len(args); i++ {
			switch strings.ToUpper(args[i]) {
			case "EX":
				secs, _ := strconv.ParseInt(args[i+1], 10, 64)
				d.expires[key] = time.Now().Add(time.Duration(secs) * time.Second)
				i++
			case "PX":
				ms, _ := strconv.ParseInt(args[i+1], 10, 64)
				d.expires[key] = time.Now().Add(time.Duration(ms) * time.Millisecond)
				i++
			}
		}
		writeRESPSimple(w, "OK")
	case "DEL", "UNLINK":
		var n int64
		for _, k := range args[1:] {
			if keyTypeInDB(d, k) != "none" {
				deleteKeyFromDB(d, k)
				n++
			}
		}
		writeRESPInt(w, n)
	case "EXISTS":
		var n int64
		for _, k := range args[1:] {
			purgeExpired(k)
			if keyTypeInDB(d, k) != "none" {
				n++
			}
		}
		writeRESPInt(w, n)
	case "HSET":
		key := args[1]
		h := d.hashes[key]
		if h == nil {
			h = make(map[string]string)
			d.hashes[key] = h
		}
		var added int64
		for i := 2; i+1 < len(args); i += 2 {
			if _, exists := h[args[i]]; !exists {
				added++
			}
			h[args[i]] = args[i+1]
		}
		writeRESPInt(w, added)
	case "HGET":
		key, field := args[1], args[2]
		if h, ok := d.hashes[key]; ok {
			if v, exists := h[field]; exists {
				writeRESPBulk(w, v)
				return
			}
		}
		writeRESPNull(w)
	case "HLEN":
		writeRESPInt(w, int64(len(d.hashes[args[1]])))
	case "HSCAN":
		h := d.hashes[args[1]]
		cursor, _ := strconv.Atoi(args[2])
		count := 10
		for i := 3; i+1 < len(args); i += 2 {
			if strings.EqualFold(args[i], "COUNT") {
				if c, err := strconv.Atoi(args[i+1]); err == nil && c > 0 {
					count = c
				}
			}
		}
		fks := make([]string, 0, len(h))
		for k := range h {
			fks = append(fks, k)
		}
		sort.Strings(fks)
		if cursor >= len(fks) {
			writeRESPScan(w, "0", nil)
			return
		}
		end := cursor + count
		nextCur := end
		if end >= len(fks) {
			end = len(fks)
			nextCur = 0
		}
		flat := make([]string, 0, (end-cursor)*2)
		for _, k := range fks[cursor:end] {
			flat = append(flat, k, h[k])
		}
		writeRESPScan(w, strconv.Itoa(nextCur), flat)
	case "HGETALL":
		h := d.hashes[args[1]]
		keys := make([]string, 0, len(h))
		for k := range h {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		fmt.Fprintf(w, "*%d\r\n", len(keys)*2)
		for _, k := range keys {
			writeRESPBulk(w, k)
			writeRESPBulk(w, h[k])
		}
	case "HDEL":
		h := d.hashes[args[1]]
		var n int64
		for _, f := range args[2:] {
			if _, ok := h[f]; ok {
				delete(h, f)
				n++
			}
		}
		if len(h) == 0 {
			delete(d.hashes, args[1])
		}
		writeRESPInt(w, n)
	case "RPUSH":
		key := args[1]
		d.lists[key] = append(d.lists[key], args[2:]...)
		writeRESPInt(w, int64(len(d.lists[key])))
	case "LLEN":
		writeRESPInt(w, int64(len(d.lists[args[1]])))
	case "LRANGE":
		l := d.lists[args[1]]
		start, _ := strconv.Atoi(args[2])
		stop, _ := strconv.Atoi(args[3])
		if start < 0 {
			start = len(l) + start
		}
		if stop < 0 {
			stop = len(l) + stop
		}
		if start < 0 {
			start = 0
		}
		if stop >= len(l) {
			stop = len(l) - 1
		}
		if start > stop || len(l) == 0 {
			writeRESPArray(w, nil)
			return
		}
		writeRESPArray(w, l[start:stop+1])
	case "LSET":
		l := d.lists[args[1]]
		idx, _ := strconv.Atoi(args[2])
		if idx < 0 || idx >= len(l) {
			writeRESPError(w, "ERR index out of range")
			return
		}
		l[idx] = args[3]
		writeRESPSimple(w, "OK")
	case "LREM":
		key := args[1]
		cnt, _ := strconv.Atoi(args[2])
		val := args[3]
		l := d.lists[key]
		var kept []string
		var removed int64
		for _, item := range l {
			if item == val && (cnt == 0 || removed < int64(cnt)) {
				removed++
				continue
			}
			kept = append(kept, item)
		}
		d.lists[key] = kept
		writeRESPInt(w, removed)
	case "SADD":
		key := args[1]
		st := d.sets[key]
		if st == nil {
			st = make(map[string]struct{})
			d.sets[key] = st
		}
		var n int64
		for _, m := range args[2:] {
			if _, ok := st[m]; !ok {
				st[m] = struct{}{}
				n++
			}
		}
		writeRESPInt(w, n)
	case "SREM":
		st := d.sets[args[1]]
		var n int64
		for _, m := range args[2:] {
			if _, ok := st[m]; ok {
				delete(st, m)
				n++
			}
		}
		if len(st) == 0 {
			delete(d.sets, args[1])
		}
		writeRESPInt(w, n)
	case "SCARD":
		writeRESPInt(w, int64(len(d.sets[args[1]])))
	case "SMEMBERS":
		st := d.sets[args[1]]
		ms := make([]string, 0, len(st))
		for m := range st {
			ms = append(ms, m)
		}
		sort.Strings(ms)
		writeRESPArray(w, ms)
	case "SSCAN":
		st := d.sets[args[1]]
		cursor, _ := strconv.Atoi(args[2])
		ms := make([]string, 0, len(st))
		for m := range st {
			ms = append(ms, m)
		}
		sort.Strings(ms)
		if cursor >= len(ms) {
			writeRESPScan(w, "0", nil)
			return
		}
		writeRESPScan(w, "0", ms[cursor:])
	case "ZADD":
		key := args[1]
		zs := d.zsets[key]
		if zs == nil {
			zs = make(map[string]float64)
			d.zsets[key] = zs
		}
		var n int64
		for i := 2; i+1 < len(args); i += 2 {
			sc, _ := strconv.ParseFloat(args[i], 64)
			m := args[i+1]
			if _, ok := zs[m]; !ok {
				n++
			}
			zs[m] = sc
		}
		writeRESPInt(w, n)
	case "ZREM":
		zs := d.zsets[args[1]]
		var n int64
		for _, m := range args[2:] {
			if _, ok := zs[m]; ok {
				delete(zs, m)
				n++
			}
		}
		if len(zs) == 0 {
			delete(d.zsets, args[1])
		}
		writeRESPInt(w, n)
	case "ZCARD":
		writeRESPInt(w, int64(len(d.zsets[args[1]])))
	case "ZSCORE":
		if zs, ok := d.zsets[args[1]]; ok {
			if sc, exists := zs[args[2]]; exists {
				writeRESPBulk(w, strconv.FormatFloat(sc, 'g', -1, 64))
				return
			}
		}
		writeRESPNull(w)
	case "ZRANGE":
		zs := d.zsets[args[1]]
		start, _ := strconv.Atoi(args[2])
		stop, _ := strconv.Atoi(args[3])
		withScores := false
		for _, a := range args[4:] {
			if strings.EqualFold(a, "WITHSCORES") {
				withScores = true
			}
		}
		type zm struct {
			m string
			s float64
		}
		list := make([]zm, 0, len(zs))
		for m, sc := range zs {
			list = append(list, zm{m: m, s: sc})
		}
		sort.Slice(list, func(i, j int) bool {
			if list[i].s != list[j].s {
				return list[i].s < list[j].s
			}
			return list[i].m < list[j].m
		})
		if start < 0 {
			start = len(list) + start
		}
		if stop < 0 {
			stop = len(list) + stop
		}
		if start < 0 {
			start = 0
		}
		if stop >= len(list) {
			stop = len(list) - 1
		}
		if start > stop || len(list) == 0 {
			writeRESPArray(w, nil)
			return
		}
		sub := list[start : stop+1]
		var out []string
		for _, item := range sub {
			out = append(out, item.m)
			if withScores {
				out = append(out, strconv.FormatFloat(item.s, 'g', -1, 64))
			}
		}
		writeRESPArray(w, out)
	case "XLEN":
		writeRESPInt(w, int64(len(d.streams[args[1]])))
	case "XRANGE":
		entries := d.streams[args[1]]
		limit := len(entries)
		for i := 4; i+1 < len(args); i += 2 {
			if strings.EqualFold(args[i], "COUNT") {
				if n, err := strconv.Atoi(args[i+1]); err == nil && n < limit {
					limit = n
				}
			}
		}
		sub := entries[:limit]
		fmt.Fprintf(w, "*%d\r\n", len(sub))
		for _, e := range sub {
			fmt.Fprintf(w, "*2\r\n")
			writeRESPBulk(w, e.id)
			fkeys := make([]string, 0, len(e.fields))
			for fk := range e.fields {
				fkeys = append(fkeys, fk)
			}
			sort.Strings(fkeys)
			fmt.Fprintf(w, "*%d\r\n", len(fkeys)*2)
			for _, fk := range fkeys {
				writeRESPBulk(w, fk)
				writeRESPBulk(w, e.fields[fk])
			}
		}
	case "CONFIG":
		if len(args) >= 3 && strings.EqualFold(args[1], "GET") {
			writeRESPArray(w, []string{"maxmemory-policy", "noeviction"})
			return
		}
		writeRESPSimple(w, "OK")
	case "CLIENT":
		if len(args) >= 2 && strings.EqualFold(args[1], "ID") {
			writeRESPInt(w, 42)
			return
		}
		writeRESPSimple(w, "OK")
	case "FLUSHDB":
		s.dbs[*curDB] = newMiniRedisDB()
		writeRESPSimple(w, "OK")
	default:
		writeRESPError(w, fmt.Sprintf("ERR unknown command '%s'", cmd))
	}
}

func allKeysInDB(d *miniRedisDB) []string {
	seen := make(map[string]struct{})
	for k := range d.strings {
		seen[k] = struct{}{}
	}
	for k := range d.hashes {
		seen[k] = struct{}{}
	}
	for k := range d.lists {
		seen[k] = struct{}{}
	}
	for k := range d.sets {
		seen[k] = struct{}{}
	}
	for k := range d.zsets {
		seen[k] = struct{}{}
	}
	for k := range d.streams {
		seen[k] = struct{}{}
	}
	out := make([]string, 0, len(seen))
	for k := range seen {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func keyTypeInDB(d *miniRedisDB, key string) string {
	if _, ok := d.strings[key]; ok {
		return "string"
	}
	if _, ok := d.hashes[key]; ok {
		return "hash"
	}
	if _, ok := d.lists[key]; ok {
		return "list"
	}
	if _, ok := d.sets[key]; ok {
		return "set"
	}
	if _, ok := d.zsets[key]; ok {
		return "zset"
	}
	if _, ok := d.streams[key]; ok {
		return "stream"
	}
	return "none"
}

func deleteKeyFromDB(d *miniRedisDB, key string) {
	delete(d.strings, key)
	delete(d.hashes, key)
	delete(d.lists, key)
	delete(d.sets, key)
	delete(d.zsets, key)
	delete(d.streams, key)
	delete(d.expires, key)
}

func readRESPCommand(r *bufio.Reader) ([]string, error) {
	line, err := r.ReadString('\n')
	if err != nil {
		return nil, err
	}
	line = strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\r")
	if line == "" {
		return nil, nil
	}
	if line[0] != '*' {
		return strings.Fields(line), nil
	}
	count, err := strconv.Atoi(line[1:])
	if err != nil {
		return nil, err
	}
	args := make([]string, 0, count)
	for i := 0; i < count; i++ {
		hdr, err := r.ReadString('\n')
		if err != nil {
			return nil, err
		}
		hdr = strings.TrimSuffix(strings.TrimSuffix(hdr, "\n"), "\r")
		if !strings.HasPrefix(hdr, "$") {
			return nil, fmt.Errorf("expected bulk header, got %q", hdr)
		}
		sz, err := strconv.Atoi(hdr[1:])
		if err != nil {
			return nil, err
		}
		buf := make([]byte, sz+2)
		if _, err := io.ReadFull(r, buf); err != nil {
			return nil, err
		}
		args = append(args, string(buf[:sz]))
	}
	return args, nil
}

func writeRESPSimple(w *bufio.Writer, s string) { fmt.Fprintf(w, "+%s\r\n", s) }
func writeRESPError(w *bufio.Writer, s string)  { fmt.Fprintf(w, "-%s\r\n", s) }
func writeRESPInt(w *bufio.Writer, n int64)     { fmt.Fprintf(w, ":%d\r\n", n) }
func writeRESPNull(w *bufio.Writer)             { fmt.Fprintf(w, "$-1\r\n") }
func writeRESPBulk(w *bufio.Writer, s string)   { fmt.Fprintf(w, "$%d\r\n%s\r\n", len(s), s) }
func writeRESPArray(w *bufio.Writer, items []string) {
	fmt.Fprintf(w, "*%d\r\n", len(items))
	for _, it := range items {
		writeRESPBulk(w, it)
	}
}
func writeRESPScan(w *bufio.Writer, cursor string, keys []string) {
	fmt.Fprintf(w, "*2\r\n")
	writeRESPBulk(w, cursor)
	writeRESPArray(w, keys)
}

// --- Tests ---

func TestCommandTokenizerAndClassifier(t *testing.T) {
	script := `
# comment line
-- sql style comment
SET "user:1" "{\"name\":\"Alice\",\"role\":\"admin\"}"
GET 'user:1'
HSET user:profile "first name" "Bob\nSmith"
`
	cmds, err := ParseCommandLines(script)
	if err != nil {
		t.Fatalf("ParseCommandLines failed: %v", err)
	}
	if len(cmds) != 3 {
		t.Fatalf("expected 3 commands, got %d: %#v", len(cmds), cmds)
	}
	if cmds[0][0] != "SET" || cmds[0][1] != "user:1" || cmds[0][2] != `{"name":"Alice","role":"admin"}` {
		t.Fatalf("unexpected cmd[0]: %#v", cmds[0])
	}
	if cmds[1][0] != "GET" || cmds[1][1] != "user:1" {
		t.Fatalf("unexpected cmd[1]: %#v", cmds[1])
	}
	if cmds[2][2] != "first name" || cmds[2][3] != "Bob\nSmith" {
		t.Fatalf("unexpected cmd[2]: %#v", cmds[2])
	}

	if _, err := TokenizeCommand(`GET "unterminated`); err == nil {
		t.Fatal("expected unterminated double quote error")
	}
	if _, err := TokenizeCommand(`GET 'unterminated`); err == nil {
		t.Fatal("expected unterminated single quote error")
	}

	readOnlyCases := [][]string{
		{"GET", "k"},
		{"MGET", "a", "b"},
		{"HGETALL", "h"},
		{"LRANGE", "l", "0", "10"},
		{"SMEMBERS", "s"},
		{"ZRANGE", "z", "0", "-1", "WITHSCORES"},
		{"XRANGE", "st", "-", "+"},
		{"SCAN", "0", "MATCH", "*"},
		{"TYPE", "k"},
		{"TTL", "k"},
		{"PTTL", "k"},
		{"MEMORY", "USAGE", "k"},
		{"STRLEN", "k"},
		{"LLEN", "l"},
		{"HLEN", "h"},
		{"SCARD", "s"},
		{"ZCARD", "z"},
		{"XLEN", "st"},
		{"DBSIZE"},
		{"INFO", "keyspace"},
		{"PING"},
		{"ECHO", "hi"},
		{"EXISTS", "k"},
		{"OBJECT", "ENCODING", "k"},
		{"CLIENT", "ID"},
		{"TIME"},
	}
	for _, tc := range readOnlyCases {
		cls := ClassifyCommand(tc)
		if !cls.IsReadOnly {
			t.Errorf("expected %v to be read-only", tc)
		}
		if cls.IsDestructive {
			t.Errorf("expected %v not to be destructive", tc)
		}
	}

	blockedCases := [][]string{
		{"SET", "k", "v"},
		{"DEL", "k"},
		{"UNLINK", "k"},
		{"FLUSHDB"},
		{"FLUSHALL"},
		{"EVAL", "return 1", "0"},
		{"EVALSHA", "abc", "0"},
		{"MIGRATE", "host", "6379", "k", "0", "1000"},
		{"CONFIG", "SET", "save", ""},
		{"CONFIG", "GET", "requirepass"},
		{"CONFIG", "GET", "*"},
		{"CONFIG", "REWRITE"},
		{"FUNCTION", "FLUSH"},
		{"ACL", "DELUSER", "alice"},
		{"RESTORE", "k", "0", "dump"},
		{"SHUTDOWN"},
		{"SCRIPT", "FLUSH"},
		{"SCRIPT", "LOAD", "return 1"},
		{"MODULE", "LIST"},
		{"ACL", "LIST"},
		{"ACL", "SETUSER", "u"},
		{"RENAME", "a", "b"},
		{"EXPIRE", "a", "10"},
		{"HSET", "h", "f", "v"},
		{"SADD", "s", "m"},
		{"ZADD", "z", "1", "m"},
		{"XADD", "st", "*", "a", "b"},
		{"UNKNOWN_CUSTOM_CMD", "arg"},
	}
	for _, tc := range blockedCases {
		cls := ClassifyCommand(tc)
		if cls.IsReadOnly {
			t.Errorf("expected %v to be blocked in read-only mode", tc)
		}
	}

	destructiveCases := [][]string{
		{"FLUSHDB"},
		{"FLUSHALL"},
		{"SHUTDOWN"},
		{"DEL", "k"},
		{"UNLINK", "k"},
		{"RENAME", "a", "b"},
		{"CONFIG", "SET", "maxmemory", "0"},
		{"CONFIG", "REWRITE"},
		{"SCRIPT", "FLUSH"},
		{"FUNCTION", "FLUSH"},
		{"RESTORE", "k", "0", "dump"},
		{"ACL", "DELUSER", "bob"},
	}
	for _, tc := range destructiveCases {
		cls := ClassifyCommand(tc)
		if !cls.IsDestructive || cls.DestructiveReason == "" {
			t.Errorf("expected %v to be classified destructive", tc)
		}
	}

	// KEYS is read-only but requires production confirmation recommending SCAN.
	keysCls := ClassifyCommand([]string{"KEYS", "*"})
	if !keysCls.IsReadOnly || !keysCls.RequiresProdConfirmation || !strings.Contains(keysCls.ProdWarningReason, "SCAN") {
		t.Fatalf("unexpected KEYS classification: %+v", keysCls)
	}

	// Session-mutating command detection.
	for _, tc := range [][]string{
		{"SELECT", "5"},
		{"AUTH", "secret"},
		{"HELLO", "3"},
		{"MULTI"},
		{"EXEC"},
		{"DISCARD"},
		{"WATCH", "k"},
		{"UNWATCH"},
		{"CLIENT", "SETNAME", "foo"},
		{"READONLY"},
		{"READWRITE"},
	} {
		if !IsSessionMutatingCommand(tc) {
			t.Errorf("expected %v to be flagged as session-mutating", tc)
		}
	}
	if IsSessionMutatingCommand([]string{"GET", "k"}) {
		t.Error("GET should not be flagged as session-mutating")
	}
}

func TestRedactSensitiveCommands(t *testing.T) {
	cases := []struct {
		in          string
		mustNotHave string
		mustHave    string
	}{
		{"AUTH topsecret", "topsecret", "AUTH [REDACTED]"},
		{"AUTH alice topsecret", "topsecret", "AUTH alice [REDACTED]"},
		{"HELLO 3 AUTH alice mypass SETNAME app", "mypass", "HELLO 3 AUTH alice [REDACTED] SETNAME app"},
		{"CONFIG SET requirepass superpw", "superpw", "CONFIG SET requirepass [REDACTED]"},
		{"CONFIG SET masterauth mpw maxmemory 100mb", "mpw", "CONFIG SET masterauth [REDACTED] maxmemory 100mb"},
		{"ACL SETUSER bob on >bobpass #deadbeef +@read", "bobpass", "ACL SETUSER bob on [REDACTED] [REDACTED] +@read"},
		{"MIGRATE 10.0.0.1 6379 k 0 1000 AUTH migpw", "migpw", "MIGRATE 10.0.0.1 6379 k 0 1000 AUTH [REDACTED]"},
		{"MIGRATE 10.0.0.1 6379 k 0 1000 AUTH2 u1 migpw2", "migpw2", "MIGRATE 10.0.0.1 6379 k 0 1000 AUTH2 u1 [REDACTED]"},
	}
	for _, tc := range cases {
		got := RedactSensitiveCommand(tc.in)
		if strings.Contains(got, tc.mustNotHave) {
			t.Errorf("RedactSensitiveCommand(%q) leaked secret: %q", tc.in, got)
		}
		if got != tc.mustHave {
			t.Errorf("RedactSensitiveCommand(%q) = %q, want %q", tc.in, got, tc.mustHave)
		}
	}

	// Non-sensitive commands remain untouched.
	if got := RedactSensitiveCommand(`SET "user:1" "hello"`); got != `SET "user:1" "hello"` {
		t.Errorf("non-sensitive command was modified: %q", got)
	}
}

func TestGroupKeysByNamespace(t *testing.T) {
	keys := []KeyMeta{
		{Key: "user:session:101", Type: "hash"},
		{Key: "user:session:102", Type: "hash"},
		{Key: "user:profile:101", Type: "string"},
		{Key: "user", Type: "string"}, // collides with folder name "user"
		{Key: "standalone", Type: "list"},
	}
	nodes := GroupKeysByNamespace(keys, ":")
	if len(nodes) != 3 {
		t.Fatalf("expected 3 root nodes (folder user + leaf standalone + leaf user), got %d: %+v", len(nodes), nodes)
	}
	if !nodes[0].IsFolder || nodes[0].Name != "user" || nodes[0].KeyCount != 3 {
		t.Fatalf("unexpected first node: %+v", nodes[0])
	}
	if len(nodes[0].Children) != 2 {
		t.Fatalf("expected 2 sub-folders under user (profile, session), got %d", len(nodes[0].Children))
	}
	if nodes[0].Children[1].Name != "session" || nodes[0].Children[1].KeyCount != 2 {
		t.Fatalf("unexpected session folder: %+v", nodes[0].Children[1])
	}
	if nodes[1].IsFolder || nodes[1].FullPath != "standalone" {
		t.Fatalf("expected leaf standalone, got %+v", nodes[1])
	}
	if nodes[2].IsFolder || nodes[2].FullPath != "user" {
		t.Fatalf("expected leaf user alongside folder user, got %+v", nodes[2])
	}
}

func TestRedisDriverEndToEndAllSixTypesAndReadOnly(t *testing.T) {
	srv := startMiniRedisServer(t)
	srv.username = "alice"
	srv.password = "s3cr3t"

	// Seed DB0 and DB2 with all 6 Redis types.
	srv.mu.Lock()
	db0 := srv.db(0)
	db0.strings["app:config:json"] = `{"feature":"enabled","limit":100}`
	db0.expires["app:config:json"] = time.Now().Add(120 * time.Second)
	db0.hashes["user:1"] = map[string]string{"name": "Ada", "role": "admin"}
	db0.lists["queue:jobs"] = []string{"job-1", "job-2", "job-3"}
	db0.sets["tags:go"] = map[string]struct{}{"pure-go": {}, "redis": {}}
	db0.zsets["scores:board"] = map[string]float64{"alice": 100.5, "bob": 250}
	db0.streams["events:audit"] = []miniStreamEntry{
		{id: "1700000000000-0", fields: map[string]string{"action": "login", "user": "ada"}},
		{id: "1700000000001-0", fields: map[string]string{"action": "query", "user": "ada"}},
	}
	db2 := srv.db(2)
	db2.strings["cache:db2"] = "hello-db2"
	srv.mu.Unlock()

	host, port := srv.hostPort()
	drv := NewDriver()
	ctx := context.Background()

	// Verify wrong password fails cleanly.
	_, err := drv.Open(ctx, driver.ConnectOptions{
		Config: model.DataSourceConfig{
			ID: "r-bad", Name: "Bad", Engine: model.EngineRedis,
			Host: host, Port: port, Username: "alice",
		},
		Credentials: model.Credentials{Password: "wrong"},
	})
	if err == nil {
		t.Fatal("expected auth failure for wrong password")
	}

	// Connect via custom DialContext (simulating SSH tunnel).
	dialCalled := false
	sessIface, err := drv.Open(ctx, driver.ConnectOptions{
		Config: model.DataSourceConfig{
			ID: "r-rw", Name: "Local Redis", Engine: model.EngineRedis,
			Host: host, Port: port, Username: "alice", Database: "0",
		},
		Credentials: model.Credentials{Password: "s3cr3t"},
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			dialCalled = true
			var d net.Dialer
			return d.DialContext(ctx, network, addr)
		},
	})
	if err != nil {
		t.Fatalf("open redis session: %v", err)
	}
	if !dialCalled {
		t.Fatal("expected custom DialContext to be invoked")
	}
	sess := sessIface.(*Session)
	defer sess.Close()

	// 1. TestConnection + INFO keyspace
	info, err := sess.TestConnection(ctx)
	if err != nil {
		t.Fatalf("TestConnection: %v", err)
	}
	if info.Engine != model.EngineRedis || info.Version != "7.2.5" || info.Database != "db0" {
		t.Fatalf("unexpected server info: %+v", info)
	}
	dbs, err := sess.ListDatabases(ctx)
	if err != nil {
		t.Fatalf("ListDatabases: %v", err)
	}
	if len(dbs) != 2 || dbs[0].Name != "db0" || dbs[0].KeysCount != 6 || dbs[1].Name != "db2" {
		t.Fatalf("unexpected dbs: %+v", dbs)
	}

	// 2. SCAN cursor pagination (limit 3 -> 2 pages)
	page1, err := sess.ScanKeys(ctx, 0, "*", 0, 3)
	if err != nil {
		t.Fatalf("ScanKeys page1: %v", err)
	}
	if len(page1.Keys) != 3 || !page1.HasMore {
		t.Fatalf("unexpected page1: len=%d hasMore=%v", len(page1.Keys), page1.HasMore)
	}
	page2, err := sess.ScanKeys(ctx, 0, "*", page1.NextCursor, 10)
	if err != nil {
		t.Fatalf("ScanKeys page2: %v", err)
	}
	if len(page2.Keys) != 3 || page2.HasMore {
		t.Fatalf("unexpected page2: len=%d hasMore=%v", len(page2.Keys), page2.HasMore)
	}

	// 3. Inspect all 6 data types + edits
	// 3a. string + JSON detection + edit keeping TTL
	strInsp, err := sess.InspectKey(ctx, 0, "app:config:json", 50, 0, 65536)
	if err != nil {
		t.Fatalf("InspectKey string: %v", err)
	}
	if strInsp.Meta.Type != "string" || strInsp.Meta.TTLSeconds <= 0 || strInsp.Meta.MemoryBytes <= 0 {
		t.Fatalf("unexpected string meta: %+v", strInsp.Meta)
	}
	if strInsp.Result.Rows[0][1].RawKind != model.KindJSON {
		t.Fatalf("expected KindJSON for JSON string value, got %s", strInsp.Result.Rows[0][1].RawKind)
	}
	if _, err := sess.ApplyKeyDelta(ctx, 0, "app:config:json", "string", model.GridEditDelta{
		ModifiedCells: []model.CellEdit{{RowIndex: 0, Column: "value", Value: `{"updated":true}`}},
	}); err != nil {
		t.Fatalf("ApplyKeyDelta string: %v", err)
	}
	strAfter, _ := sess.InspectKey(ctx, 0, "app:config:json", 50, 0, 65536)
	if strAfter.Result.Rows[0][1].Display != `{"updated":true}` || strAfter.Meta.TTLSeconds <= 0 {
		t.Fatalf("expected updated string with preserved TTL, got val=%q ttl=%d", strAfter.Result.Rows[0][1].Display, strAfter.Meta.TTLSeconds)
	}

	// 3b. hash inspect + add/edit/delete
	hashInsp, err := sess.InspectKey(ctx, 0, "user:1", 50, 0, 65536)
	if err != nil || hashInsp.Meta.Type != "hash" || len(hashInsp.Result.Rows) != 2 {
		t.Fatalf("InspectKey hash failed: %v %+v", err, hashInsp)
	}
	if _, err := sess.ApplyKeyDelta(ctx, 0, "user:1", "hash", model.GridEditDelta{
		ModifiedCells: []model.CellEdit{{RowIndex: 0, Column: "value", Value: "Ada Lovelace", KeyValues: map[string]model.CellValue{"field": {Display: "name"}}}},
		InsertedRows:  []model.RowInsert{{Values: map[string]string{"field": "email", "value": "ada@example.com"}}},
		DeletedRows:   []model.RowDelete{{RowIndex: 1, KeyValues: map[string]model.CellValue{"field": {Display: "role"}}}},
	}); err != nil {
		t.Fatalf("ApplyKeyDelta hash: %v", err)
	}
	hashAfter, _ := sess.InspectKey(ctx, 0, "user:1", 50, 0, 65536)
	if len(hashAfter.Result.Rows) != 2 || hashAfter.Result.Rows[0][0].Display != "email" || hashAfter.Result.Rows[1][1].Display != "Ada Lovelace" {
		t.Fatalf("unexpected hash after edit: %+v", hashAfter.Result.Rows)
	}

	// 3c. list inspect (paginated) + edit + append
	listInsp, err := sess.InspectKey(ctx, 0, "queue:jobs", 2, 0, 65536)
	if err != nil || listInsp.Meta.Type != "list" || len(listInsp.Result.Rows) != 2 || !listInsp.Result.HasMore {
		t.Fatalf("InspectKey list failed: %v %+v", err, listInsp)
	}
	if _, err := sess.ApplyKeyDelta(ctx, 0, "queue:jobs", "list", model.GridEditDelta{
		ModifiedCells: []model.CellEdit{{RowIndex: 0, Column: "value", Value: "job-1-done", KeyValues: map[string]model.CellValue{"index": {Display: "0"}}}},
		InsertedRows:  []model.RowInsert{{Values: map[string]string{"value": "job-4"}}},
	}); err != nil {
		t.Fatalf("ApplyKeyDelta list: %v", err)
	}
	listAfter, _ := sess.InspectKey(ctx, 0, "queue:jobs", 10, 0, 65536)
	if len(listAfter.Result.Rows) != 4 || listAfter.Result.Rows[0][1].Display != "job-1-done" || listAfter.Result.Rows[3][1].Display != "job-4" {
		t.Fatalf("unexpected list after edit: %+v", listAfter.Result.Rows)
	}

	// 3d. set inspect + add/delete
	setInsp, err := sess.InspectKey(ctx, 0, "tags:go", 50, 0, 65536)
	if err != nil || setInsp.Meta.Type != "set" || len(setInsp.Result.Rows) != 2 {
		t.Fatalf("InspectKey set failed: %v %+v", err, setInsp)
	}
	if _, err := sess.ApplyKeyDelta(ctx, 0, "tags:go", "set", model.GridEditDelta{
		InsertedRows: []model.RowInsert{{Values: map[string]string{"member": "nativeidea"}}},
		DeletedRows:  []model.RowDelete{{RowIndex: 0, KeyValues: map[string]model.CellValue{"member": {Display: "pure-go"}}}},
	}); err != nil {
		t.Fatalf("ApplyKeyDelta set: %v", err)
	}
	setAfter, _ := sess.InspectKey(ctx, 0, "tags:go", 50, 0, 65536)
	if len(setAfter.Result.Rows) != 2 || setAfter.Result.Rows[0][0].Display != "nativeidea" {
		t.Fatalf("unexpected set after edit: %+v", setAfter.Result.Rows)
	}

	// 3e. zset inspect + add/update/delete
	zsetInsp, err := sess.InspectKey(ctx, 0, "scores:board", 50, 0, 65536)
	if err != nil || zsetInsp.Meta.Type != "zset" || len(zsetInsp.Result.Rows) != 2 {
		t.Fatalf("InspectKey zset failed: %v %+v", err, zsetInsp)
	}
	if _, err := sess.ApplyKeyDelta(ctx, 0, "scores:board", "zset", model.GridEditDelta{
		ModifiedCells: []model.CellEdit{{RowIndex: 0, Column: "score", Value: "300.5", KeyValues: map[string]model.CellValue{"member": {Display: "alice"}}}},
		InsertedRows:  []model.RowInsert{{Values: map[string]string{"member": "carol", "score": "50"}}},
		DeletedRows:   []model.RowDelete{{RowIndex: 1, KeyValues: map[string]model.CellValue{"member": {Display: "bob"}}}},
	}); err != nil {
		t.Fatalf("ApplyKeyDelta zset: %v", err)
	}
	zsetAfter, _ := sess.InspectKey(ctx, 0, "scores:board", 50, 0, 65536)
	if len(zsetAfter.Result.Rows) != 2 || zsetAfter.Result.Rows[0][0].Display != "carol" || zsetAfter.Result.Rows[1][1].Display != "300.5" {
		t.Fatalf("unexpected zset after edit: %+v", zsetAfter.Result.Rows)
	}

	// 3f. stream inspect (with JSON fields)
	streamInsp, err := sess.InspectKey(ctx, 0, "events:audit", 50, 0, 65536)
	if err != nil || streamInsp.Meta.Type != "stream" || len(streamInsp.Result.Rows) != 2 {
		t.Fatalf("InspectKey stream failed: %v %+v", err, streamInsp)
	}
	if streamInsp.Result.Rows[0][1].RawKind != model.KindJSON {
		t.Fatalf("expected stream fields cell RawKind=json, got %s", streamInsp.Result.Rows[0][1].RawKind)
	}

	// 4. Graceful fallback when MEMORY USAGE is unsupported
	srv.mu.Lock()
	srv.disableMemoryUsage = true
	srv.mu.Unlock()
	memFallback, err := sess.InspectKey(ctx, 0, "app:config:json", 50, 0, 65536)
	if err != nil || memFallback.Meta.MemoryBytes != -1 {
		t.Fatalf("expected graceful MEMORY USAGE fallback (-1), got err=%v mem=%d", err, memFallback.Meta.MemoryBytes)
	}

	// 5. TTL edit (SetTTL + PERSIST) and DeleteKey
	if err := sess.SetTTL(ctx, 0, "app:config:json", -1); err != nil {
		t.Fatalf("SetTTL persist: %v", err)
	}
	if afterPersist, _ := sess.InspectKey(ctx, 0, "app:config:json", 10, 0, 65536); afterPersist.Meta.TTLSeconds != -1 {
		t.Fatalf("expected persistent TTL=-1, got %d", afterPersist.Meta.TTLSeconds)
	}
	if err := sess.SetTTL(ctx, 0, "app:config:json", 60); err != nil {
		t.Fatalf("SetTTL expire: %v", err)
	}
	if delN, err := sess.DeleteKey(ctx, 2, "cache:db2"); err != nil || delN != 1 {
		t.Fatalf("DeleteKey db2: n=%d err=%v", delN, err)
	}

	// 6. Command Console execution (scalar, pair, array, nil)
	resPing, err := sess.Query(ctx, `PING "hello redis"`, driver.QueryOptions{})
	if err != nil || len(resPing.Rows) != 1 || resPing.Rows[0][0].Display != "hello redis" {
		t.Fatalf("Query PING failed: %v %+v", err, resPing)
	}
	resHash, err := sess.Query(ctx, `HGETALL user:1`, driver.QueryOptions{})
	if err != nil || len(resHash.Columns) != 2 || resHash.Columns[0].Name != "field" {
		t.Fatalf("Query HGETALL failed: %v %+v", err, resHash)
	}
	resNil, err := sess.Query(ctx, `GET nonexistent:key`, driver.QueryOptions{})
	if err != nil || len(resNil.Rows) != 1 || !resNil.Rows[0][0].IsNull {
		t.Fatalf("Query GET missing key failed: %v %+v", err, resNil)
	}

	// 7. Strict Read-Only Session (Layer 2 + Layer 3 hook)
	roIface, err := drv.Open(ctx, driver.ConnectOptions{
		Config: model.DataSourceConfig{
			ID: "r-ro", Name: "Prod Redis RO", Engine: model.EngineRedis,
			Host: host, Port: port, Username: "alice", Database: "0", ReadOnly: true,
		},
		Credentials: model.Credentials{Password: "s3cr3t"},
	})
	if err != nil {
		t.Fatalf("open read-only redis: %v", err)
	}
	roSess := roIface.(*Session)
	defer roSess.Close()

	if _, err := roSess.Query(ctx, `GET app:config:json`, driver.QueryOptions{}); err != nil {
		t.Fatalf("read-only GET should succeed: %v", err)
	}
	if _, err := roSess.Query(ctx, `SET forbidden 1`, driver.QueryOptions{}); !errors.Is(err, driver.ErrReadOnly) {
		t.Fatalf("expected ErrReadOnly for SET, got %v", err)
	}
	if _, err := roSess.Query(ctx, `FLUSHDB`, driver.QueryOptions{}); !errors.Is(err, driver.ErrReadOnly) {
		t.Fatalf("expected ErrReadOnly for FLUSHDB, got %v", err)
	}
	// P1-5: CONFIG GET must be blocked in read-only mode (both Query and Layer-3 hook).
	if _, err := roSess.Query(ctx, `CONFIG GET requirepass`, driver.QueryOptions{}); !errors.Is(err, driver.ErrReadOnly) {
		t.Fatalf("expected ErrReadOnly for CONFIG GET requirepass, got %v", err)
	}
	if _, err := roSess.Query(ctx, `CONFIG GET *`, driver.QueryOptions{}); !errors.Is(err, driver.ErrReadOnly) {
		t.Fatalf("expected ErrReadOnly for CONFIG GET *, got %v", err)
	}
	if err := roSess.client.Do(ctx, "CONFIG", "GET", "requirepass").Err(); !errors.Is(err, driver.ErrReadOnly) {
		t.Fatalf("expected Layer-3 readOnlyHook to block CONFIG GET requirepass, got %v", err)
	}
	if err := roSess.SetStringKeepTTL(ctx, 0, "app:config:json", "nope"); !errors.Is(err, driver.ErrReadOnly) {
		t.Fatalf("expected ErrReadOnly for SetStringKeepTTL, got %v", err)
	}
	if _, err := roSess.DeleteKey(ctx, 0, "app:config:json"); !errors.Is(err, driver.ErrReadOnly) {
		t.Fatalf("expected ErrReadOnly for DeleteKey, got %v", err)
	}
	// Verify Layer-3 hook directly blocks even a low-level client.Set call.
	if err := roSess.client.Set(ctx, "bypass", "1", 0).Err(); !errors.Is(err, driver.ErrReadOnly) {
		t.Fatalf("expected Layer-3 readOnlyHook to block client.Set, got %v", err)
	}
}

func TestRedisSessionCloseZeroGoroutineLeaks(t *testing.T) {
	srv := startMiniRedisServer(t)
	host, port := srv.hostPort()

	// Warm up runtime and measure baseline goroutines.
	runtime.GC()
	time.Sleep(30 * time.Millisecond)
	before := runtime.NumGoroutine()

	drv := NewDriver()
	ctx := context.Background()
	for i := 0; i < 3; i++ {
		sess, err := drv.Open(ctx, driver.ConnectOptions{
			Config: model.DataSourceConfig{
				ID: fmt.Sprintf("r-leak-%d", i), Name: "LeakCheck", Engine: model.EngineRedis,
				Host: host, Port: port,
			},
		})
		if err != nil {
			t.Fatalf("open #%d: %v", i, err)
		}
		if _, err := sess.TestConnection(ctx); err != nil {
			t.Fatalf("ping #%d: %v", i, err)
		}
		if err := sess.Close(); err != nil {
			t.Fatalf("close #%d: %v", i, err)
		}
	}

	// Wait briefly for closed pool/conn goroutines to exit.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		runtime.GC()
		if runtime.NumGoroutine() <= before+1 {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	after := runtime.NumGoroutine()
	if after > before+2 {
		t.Fatalf("possible goroutine leak after Close(): before=%d after=%d", before, after)
	}
}

func TestRedisSelectPoolIsolationAndP2Fixes(t *testing.T) {
	srv := startMiniRedisServer(t)
	srv.mu.Lock()
	srv.db(0).strings["shared:key"] = "from-db0"
	srv.db(5).strings["shared:key"] = "from-db5"
	srv.db(5).strings["only:db5"] = "must-stay-untouched"
	srv.db(0).lists["mylist"] = []string{"a", "b", "c", "d"}
	srv.db(0).zsets["myzset"] = map[string]float64{"m1": 10.5, "m2": 20}
	srv.db(0).hashes["bighash"] = map[string]string{"f1": "v1", "f2": "v2", "f3": "v3", "f4": "v4", "f5": "v5"}
	srv.db(0).strings["ttlkey"] = "v0"
	srv.db(0).expires["ttlkey"] = time.Now().Add(90 * time.Second)
	srv.mu.Unlock()

	host, port := srv.hostPort()
	drv := NewDriver()
	ctx := context.Background()

	sessIface, err := drv.Open(ctx, driver.ConnectOptions{
		Config: model.DataSourceConfig{
			ID: "r-iso", Name: "Iso", Engine: model.EngineRedis,
			Host: host, Port: port, Database: "0",
		},
	})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	sess := sessIface.(*Session)
	defer sess.Close()

	// P1-2: Execute SELECT 5 in console on db0 session; shared db0 pool must remain strictly on db0.
	if _, err := sess.Query(ctx, "SELECT 5", driver.QueryOptions{Schema: "db0"}); err != nil {
		t.Fatalf("SELECT 5 failed: %v", err)
	}

	page, err := sess.ScanKeys(ctx, 0, "*", 0, 50)
	if err != nil {
		t.Fatalf("ScanKeys db0 after SELECT 5: %v", err)
	}
	for _, km := range page.Keys {
		if km.Key == "only:db5" {
			t.Fatalf("db0 SCAN polluted by SELECT 5: saw db5 key %q", km.Key)
		}
	}
	insp, err := sess.InspectKey(ctx, 0, "shared:key", 10, 0, 65536)
	if err != nil || insp.Result.Rows[0][1].Display != "from-db0" {
		t.Fatalf("expected InspectKey db0 to return from-db0, got err=%v rows=%+v", err, insp)
	}
	if _, err := sess.DeleteKey(ctx, 0, "shared:key"); err != nil {
		t.Fatalf("DeleteKey db0: %v", err)
	}
	// Verify db5's shared:key was NOT deleted!
	insp5, err := sess.InspectKey(ctx, 5, "shared:key", 10, 0, 65536)
	if err != nil || insp5.Result.Rows[0][1].Display != "from-db5" {
		t.Fatalf("db5 key was unexpectedly touched by db0 DeleteKey: err=%v insp=%+v", err, insp5)
	}

	// P1-1: Verify qr.Statement redacts sensitive command.
	resCfg, err := sess.Query(ctx, "CONFIG SET requirepass should_not_leak", driver.QueryOptions{})
	if err != nil {
		t.Fatalf("CONFIG SET query: %v", err)
	}
	if strings.Contains(resCfg.Statement, "should_not_leak") || !strings.Contains(resCfg.Statement, RedactedPlaceholder) {
		t.Fatalf("qr.Statement leaked secret: %q", resCfg.Statement)
	}

	// P2-1: List DeletedRows + ZSet member rename.
	if _, err := sess.ApplyKeyDelta(ctx, 0, "mylist", "list", model.GridEditDelta{
		DeletedRows: []model.RowDelete{
			{RowIndex: 1, KeyValues: map[string]model.CellValue{"index": {Display: "1"}}},
			{RowIndex: 3, KeyValues: map[string]model.CellValue{"index": {Display: "3"}}},
		},
	}); err != nil {
		t.Fatalf("list delete rows: %v", err)
	}
	listInsp, _ := sess.InspectKey(ctx, 0, "mylist", 10, 0, 65536)
	if len(listInsp.Result.Rows) != 2 || listInsp.Result.Rows[0][1].Display != "a" || listInsp.Result.Rows[1][1].Display != "c" {
		t.Fatalf("unexpected list after deleting indices 1 and 3: %+v", listInsp.Result.Rows)
	}

	if _, err := sess.ApplyKeyDelta(ctx, 0, "myzset", "zset", model.GridEditDelta{
		ModifiedCells: []model.CellEdit{
			{RowIndex: 0, Column: "member", Value: "m1_renamed", KeyValues: map[string]model.CellValue{"member": {Display: "m1"}}},
		},
	}); err != nil {
		t.Fatalf("zset member rename: %v", err)
	}
	zInsp, _ := sess.InspectKey(ctx, 0, "myzset", 10, 0, 65536)
	if len(zInsp.Result.Rows) != 2 || zInsp.Result.Rows[0][0].Display != "m1_renamed" || zInsp.Result.Rows[0][1].Display != "10.5" {
		t.Fatalf("unexpected zset after member rename: %+v", zInsp.Result.Rows)
	}

	// P2-2: Large hash bounded HSCAN path.
	origThresh := largeHashScanThreshold
	largeHashScanThreshold = 2
	defer func() { largeHashScanThreshold = origThresh }()
	hInsp, err := sess.InspectKey(ctx, 0, "bighash", 3, 0, 65536)
	if err != nil || hInsp.Result.TotalRows != 5 || len(hInsp.Result.Rows) != 3 || !hInsp.Result.HasMore {
		t.Fatalf("large hash HSCAN failed: err=%v res=%+v", err, hInsp)
	}

	// P2-2: SetStringKeepTTL uses atomic KEEPTTL, and fails cleanly if fallback PTTL errors.
	if err := sess.SetStringKeepTTL(ctx, 0, "ttlkey", "v1"); err != nil {
		t.Fatalf("SetStringKeepTTL atomic: %v", err)
	}
	ttlInsp, _ := sess.InspectKey(ctx, 0, "ttlkey", 10, 0, 65536)
	if ttlInsp.Result.Rows[0][1].Display != "v1" || ttlInsp.Meta.TTLSeconds <= 0 {
		t.Fatalf("expected atomic KEEPTTL to preserve TTL, got val=%q ttl=%d", ttlInsp.Result.Rows[0][1].Display, ttlInsp.Meta.TTLSeconds)
	}
	srv.mu.Lock()
	srv.disableKeepTTL = true
	srv.failPTTL = true
	srv.mu.Unlock()
	if err := sess.SetStringKeepTTL(ctx, 0, "ttlkey", "v2_should_fail"); err == nil {
		t.Fatal("expected SetStringKeepTTL to fail when KEEPTTL unsupported and PTTL fails")
	}
	srv.mu.Lock()
	srv.failPTTL = false
	srv.mu.Unlock()
	ttlAfterErr, _ := sess.InspectKey(ctx, 0, "ttlkey", 10, 0, 65536)
	if ttlAfterErr.Result.Rows[0][1].Display != "v1" || ttlAfterErr.Meta.TTLSeconds <= 0 {
		t.Fatalf("expected value and TTL untouched after PTTL error, got val=%q ttl=%d", ttlAfterErr.Result.Rows[0][1].Display, ttlAfterErr.Meta.TTLSeconds)
	}
}
