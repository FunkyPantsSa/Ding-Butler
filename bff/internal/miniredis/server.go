package miniredis

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"path"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Server is a lightweight embedded RESP2 Redis-compatible placeholder server.
// It enables both Go (go-redis) and Python (redis-py) clients to run out-of-the-box
// when an external Redis 7 instance is not yet available.
type Server struct {
	lis     net.Listener
	mu      sync.Mutex
	kv      map[string]kvItem
	zsets   map[string][]zMember
	streams map[string]*streamData
	scanIDs map[string]uint64
	scanSeq uint64
	seq     atomic.Int64
	closed  atomic.Bool
}

type kvItem struct {
	val       string
	expiresAt time.Time
}

type zMember struct {
	score  float64
	member string
}

type streamEntry struct {
	id     string
	fields []string
}

type streamGroup struct {
	lastIdx int
	pending map[string]pendingEntry
}

type pendingEntry struct {
	consumer string
	entry    streamEntry
}

type streamData struct {
	entries []streamEntry
	groups  map[string]*streamGroup
}

func Start(addr string) (*Server, error) {
	lis, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, err
	}
	s := &Server{
		lis:     lis,
		kv:      make(map[string]kvItem),
		zsets:   make(map[string][]zMember),
		streams: make(map[string]*streamData),
	}
	go s.acceptLoop()
	log.Printf("[miniredis] embedded RESP server listening on %s (placeholder for Redis 7)", lis.Addr().String())
	return s, nil
}

func (s *Server) Addr() string {
	return s.lis.Addr().String()
}

func (s *Server) Close() error {
	s.closed.Store(true)
	return s.lis.Close()
}

func (s *Server) acceptLoop() {
	for {
		conn, err := s.lis.Accept()
		if err != nil {
			if s.closed.Load() {
				return
			}
			continue
		}
		go s.handleConn(conn)
	}
}

func (s *Server) handleConn(conn net.Conn) {
	defer conn.Close()
	r := bufio.NewReader(conn)
	w := bufio.NewWriter(conn)
	for {
		args, err := readRESP(r)
		if err != nil {
			if err != io.EOF {
				return
			}
			return
		}
		if len(args) == 0 {
			continue
		}
		resp := s.exec(args)
		_, _ = w.WriteString(resp)
		if err := w.Flush(); err != nil {
			return
		}
		if strings.EqualFold(args[0], "QUIT") {
			return
		}
	}
}

func readRESP(r *bufio.Reader) ([]string, error) {
	line, err := r.ReadString('\n')
	if err != nil {
		return nil, err
	}
	line = strings.TrimRight(line, "\r\n")
	if line == "" {
		return nil, nil
	}
	if !strings.HasPrefix(line, "*") {
		return strings.Fields(line), nil
	}
	n, err := strconv.Atoi(line[1:])
	if err != nil || n < 0 {
		return nil, fmt.Errorf("invalid array len")
	}
	args := make([]string, 0, n)
	for i := 0; i < n; i++ {
		hdr, err := r.ReadString('\n')
		if err != nil {
			return nil, err
		}
		hdr = strings.TrimRight(hdr, "\r\n")
		if !strings.HasPrefix(hdr, "$") {
			return nil, fmt.Errorf("expected bulk string")
		}
		blen, err := strconv.Atoi(hdr[1:])
		if err != nil || blen < 0 {
			args = append(args, "")
			continue
		}
		buf := make([]byte, blen+2)
		if _, err := io.ReadFull(r, buf); err != nil {
			return nil, err
		}
		args = append(args, string(buf[:blen]))
	}
	return args, nil
}

func bulk(v string) string {
	return fmt.Sprintf("$%d\r\n%s\r\n", len(v), v)
}

func nilBulk() string {
	return "$-1\r\n"
}

func simple(v string) string {
	return "+" + v + "\r\n"
}

func errResp(v string) string {
	return "-ERR " + v + "\r\n"
}

func intResp(n int64) string {
	return fmt.Sprintf(":%d\r\n", n)
}

func (s *Server) exec(args []string) string {
	cmd := strings.ToUpper(args[0])
	switch cmd {
	case "PING":
		if len(args) > 1 {
			return bulk(args[1])
		}
		return simple("PONG")
	case "ECHO":
		if len(args) > 1 {
			return bulk(args[1])
		}
		return bulk("")
	case "QUIT", "SELECT", "AUTH":
		return simple("OK")
	case "CLIENT":
		return simple("OK")
	case "HELLO":
		return "%2\r\n" + bulk("server") + bulk("miniredis") + bulk("proto") + intResp(2)
	case "INFO":
		return bulk("# Server\r\nredis_version:7.0.0-embedded\r\n")
	case "SET":
		return s.cmdSet(args[1:])
	case "GET":
		return s.cmdGet(args[1:])
	case "DEL":
		return s.cmdDel(args[1:])
	case "EXISTS":
		return s.cmdExists(args[1:])
	case "EXPIRE":
		return s.cmdExpire(args[1:])
	case "TTL":
		return s.cmdTTL(args[1:], false)
	case "PTTL":
		return s.cmdTTL(args[1:], true)
	case "TYPE", "SCAN", "DBSIZE", "STRLEN", "DUMP", "PEXPIRETIME", "PEXPIREAT", "EVAL":
		return s.cmdAdmin(cmd, args[1:])
	case "INCR":
		return s.cmdIncr(args[1:])
	case "ZADD":
		return s.cmdZAdd(args[1:])
	case "ZRANGEBYSCORE":
		return s.cmdZRangeByScore(args[1:])
	case "ZREMRANGEBYSCORE":
		return s.cmdZRemRangeByScore(args[1:])
	case "ZCARD":
		return s.cmdZCard(args[1:])
	case "XADD":
		return s.cmdXAdd(args[1:])
	case "XGROUP":
		return s.cmdXGroup(args[1:])
	case "XREADGROUP":
		return s.cmdXReadGroup(args[1:])
	case "XACK":
		return s.cmdXAck(args[1:])
	case "XLEN":
		return s.cmdXLen(args[1:])
	default:
		return simple("OK")
	}
}

func (s *Server) isExpiredLocked(k string) bool {
	item, ok := s.kv[k]
	if !ok {
		return true
	}
	if !item.expiresAt.IsZero() && time.Now().After(item.expiresAt) {
		delete(s.kv, k)
		delete(s.scanIDs, k)
		return true
	}
	return false
}

func (s *Server) cmdSet(args []string) string {
	if len(args) < 2 {
		return errResp("wrong number of arguments for SET")
	}
	key, val := args[0], args[1]
	var exp time.Time
	nx := false
	for i := 2; i < len(args); i++ {
		opt := strings.ToUpper(args[i])
		switch opt {
		case "EX":
			if i+1 < len(args) {
				sec, _ := strconv.Atoi(args[i+1])
				exp = time.Now().Add(time.Duration(sec) * time.Second)
				i++
			}
		case "PX":
			if i+1 < len(args) {
				ms, _ := strconv.Atoi(args[i+1])
				exp = time.Now().Add(time.Duration(ms) * time.Millisecond)
				i++
			}
		case "NX":
			nx = true
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if nx && s.adminKeyTypeLocked(key) != "none" {
		return nilBulk()
	}
	s.kv[key] = kvItem{val: val, expiresAt: exp}
	delete(s.zsets, key)
	delete(s.streams, key)
	return simple("OK")
}

func (s *Server) cmdGet(args []string) string {
	if len(args) < 1 {
		return errResp("wrong number of arguments")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.isExpiredLocked(args[0]) {
		return nilBulk()
	}
	return bulk(s.kv[args[0]].val)
}

func (s *Server) cmdDel(args []string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var n int64
	for _, k := range args {
		if s.adminKeyTypeLocked(k) != "none" {
			delete(s.kv, k)
			delete(s.zsets, k)
			delete(s.streams, k)
			delete(s.scanIDs, k)
			n++
		}
	}
	return intResp(n)
}

func (s *Server) cmdExists(args []string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var n int64
	for _, k := range args {
		if s.adminKeyTypeLocked(k) != "none" {
			n++
		}
	}
	return intResp(n)
}

// Management commands operate under the same mutex as normal mutations. The
// embedded server implements only the two named administration scripts, not a
// general Lua interpreter; unsupported scripts fail closed.
func (s *Server) adminKeyTypeLocked(key string) string {
	if !s.isExpiredLocked(key) {
		return "string"
	}
	if _, ok := s.zsets[key]; ok {
		return "zset"
	}
	if _, ok := s.streams[key]; ok {
		return "stream"
	}
	return "none"
}

func (s *Server) adminExpiryLocked(key string) int64 {
	if s.adminKeyTypeLocked(key) == "none" {
		return -2
	}
	if item, ok := s.kv[key]; ok && !item.expiresAt.IsZero() {
		return item.expiresAt.UnixMilli()
	}
	return -1
}

func (s *Server) adminDumpLocked(key string) string {
	kind := s.adminKeyTypeLocked(key)
	var value any
	if kind == "string" {
		value = s.kv[key].val
	} else if kind == "zset" {
		members := make([][2]any, 0, len(s.zsets[key]))
		for _, member := range s.zsets[key] {
			members = append(members, [2]any{member.member, member.score})
		}
		sort.Slice(members, func(i, j int) bool { return members[i][0].(string) < members[j][0].(string) })
		value = members
	} else {
		return ""
	}
	// An embedded-only deterministic dump; no RDB import/export is advertised.
	raw, _ := json.Marshal([]any{kind, value})
	return string(raw)
}

func (s *Server) cmdAdmin(cmd string, args []string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch cmd {
	case "PEXPIREAT":
		if len(args) != 2 {
			return errResp("wrong number of arguments")
		}
		expiry, err := strconv.ParseInt(args[1], 10, 64)
		if err != nil {
			return errResp("invalid expiration")
		}
		if s.adminKeyTypeLocked(args[0]) != "string" {
			return intResp(0)
		}
		item := s.kv[args[0]]
		item.expiresAt = time.UnixMilli(expiry)
		s.kv[args[0]] = item
		s.isExpiredLocked(args[0])
		return intResp(1)
	case "TYPE", "STRLEN", "DUMP", "PEXPIRETIME":
		if len(args) != 1 {
			return errResp("wrong number of arguments")
		}
		key := args[0]
		kind := s.adminKeyTypeLocked(key)
		switch cmd {
		case "TYPE":
			return simple(kind)
		case "PEXPIRETIME":
			return intResp(s.adminExpiryLocked(key))
		case "DUMP":
			if kind == "none" {
				return nilBulk()
			}
			if dump := s.adminDumpLocked(key); dump != "" {
				return bulk(dump)
			}
			return errResp("DUMP supports only strings and sorted sets in embedded mode")
		case "STRLEN":
			if kind == "none" {
				return intResp(0)
			}
			if kind != "string" {
				return "-WRONGTYPE Operation against a key holding the wrong kind of value\r\n"
			}
			return intResp(int64(len(s.kv[key].val)))
		}
	case "DBSIZE", "SCAN":
		keys := map[string]bool{}
		for key := range s.kv {
			if s.adminKeyTypeLocked(key) != "none" {
				keys[key] = true
			}
		}
		for key := range s.zsets {
			keys[key] = true
		}
		for key := range s.streams {
			keys[key] = true
		}
		if cmd == "DBSIZE" {
			return intResp(int64(len(keys)))
		}
		if len(args) < 1 {
			return errResp("missing cursor")
		}
		cursor, err := strconv.ParseUint(args[0], 10, 64)
		if err != nil {
			return errResp("invalid cursor")
		}
		count, pattern := 10, "*"
		for i := 1; i+1 < len(args); i += 2 {
			switch strings.ToUpper(args[i]) {
			case "MATCH":
				pattern = args[i+1]
			case "COUNT":
				count, err = strconv.Atoi(args[i+1])
				if err != nil || count < 1 || count > 1000 {
					return errResp("invalid scan count")
				}
			default:
				return errResp("unsupported scan option")
			}
		}
		ordered := make([]string, 0, len(keys))
		for key := range keys {
			ordered = append(ordered, key)
		}
		sort.Strings(ordered)
		if s.scanIDs == nil {
			s.scanIDs = make(map[string]uint64)
		}
		for key := range s.scanIDs {
			if !keys[key] {
				delete(s.scanIDs, key)
			}
		}
		for _, key := range ordered {
			if _, ok := s.scanIDs[key]; !ok {
				s.scanSeq++
				s.scanIDs[key] = s.scanSeq
			}
		}
		// Stable per-key positions preserve SCAN's surviving-key guarantee when
		// management deletes earlier pages. A sorted-array index would skip keys.
		sort.Slice(ordered, func(i, j int) bool { return s.scanIDs[ordered[i]] < s.scanIDs[ordered[j]] })
		matched := []string{}
		var next uint64
		examined := 0
		for i, key := range ordered {
			position := s.scanIDs[key]
			if position <= cursor {
				continue
			}
			examined++
			if ok, _ := path.Match(pattern, key); ok {
				matched = append(matched, key)
			}
			if examined == count {
				if i+1 < len(ordered) {
					next = position
				}
				break
			}
		}
		response := "*2\r\n" + bulk(strconv.FormatUint(next, 10)) + fmt.Sprintf("*%d\r\n", len(matched))
		for _, key := range matched {
			response += bulk(key)
		}
		return response
	case "EVAL":
		if len(args) < 3 {
			return errResp("invalid script arguments")
		}
		numKeys, err := strconv.Atoi(args[1])
		if err != nil || numKeys < 1 || numKeys > 2 || len(args) < 2+numKeys {
			return errResp("unsupported script key count")
		}
		key := args[2]
		kind := s.adminKeyTypeLocked(key)
		if strings.HasPrefix(args[0], "-- ding-butler:calibration-pending-clear:v1\n") && numKeys == 2 && len(args) == 5 {
			if s.adminKeyTypeLocked(key) == "string" && s.kv[key].val != args[4] {
				return intResp(0)
			}
			for _, target := range args[2:4] {
				delete(s.kv, target)
				delete(s.zsets, target)
				delete(s.streams, target)
				delete(s.scanIDs, target)
			}
			return intResp(1)
		}
		if numKeys != 1 {
			return errResp("unsupported embedded script")
		}
		if strings.HasPrefix(args[0], "-- ding-butler:redis-cache-snapshot:v1\n") && len(args) == 3 {
			length := len(s.kv[key].val)
			if kind == "zset" {
				length = len(s.zsets[key])
			}
			if kind != "string" && kind != "zset" || kind == "string" && length > 16384 || kind == "zset" && length > 1000 {
				return nilBulk()
			}
			dump := s.adminDumpLocked(key)
			if len(dump) > 65536 {
				return nilBulk()
			}
			return "*4\r\n" + bulk(dump) + bulk(strconv.FormatInt(s.adminExpiryLocked(key), 10)) + bulk(kind) + intResp(int64(length))
		}
		if strings.HasPrefix(args[0], "-- ding-butler:redis-cache-delete:v1\n") && len(args) == 6 {
			if kind == "none" {
				return intResp(0)
			}
			if kind != args[5] || s.adminDumpLocked(key) != args[3] || strconv.FormatInt(s.adminExpiryLocked(key), 10) != args[4] {
				return intResp(-1)
			}
			delete(s.kv, key)
			delete(s.zsets, key)
			return intResp(1)
		}
		return errResp("unsupported embedded script")
	}
	return errResp("unsupported management command")
}

func (s *Server) cmdExpire(args []string) string {
	if len(args) < 2 {
		return intResp(0)
	}
	sec, _ := strconv.Atoi(args[1])
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.isExpiredLocked(args[0]) {
		return intResp(0)
	}
	item := s.kv[args[0]]
	item.expiresAt = time.Now().Add(time.Duration(sec) * time.Second)
	s.kv[args[0]] = item
	return intResp(1)
}

func (s *Server) cmdTTL(args []string, milliseconds bool) string {
	if len(args) != 1 {
		return errResp("wrong number of arguments for TTL/PTTL")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	key := args[0]
	item, ok := s.kv[key]
	if !ok {
		if _, ok := s.zsets[key]; ok {
			return intResp(-1)
		}
		if _, ok := s.streams[key]; ok {
			return intResp(-1)
		}
		return intResp(-2)
	}
	if item.expiresAt.IsZero() {
		return intResp(-1)
	}
	remaining := time.Until(item.expiresAt)
	if remaining <= 0 {
		delete(s.kv, key)
		return intResp(-2)
	}
	if milliseconds {
		return intResp(remaining.Milliseconds())
	}
	// Redis rounds a TTL expressed in seconds to the nearest second.
	return intResp(int64((remaining + 500*time.Millisecond) / time.Second))
}

func (s *Server) cmdIncr(args []string) string {
	if len(args) < 1 {
		return errResp("missing key")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var cur int64
	if !s.isExpiredLocked(args[0]) {
		cur, _ = strconv.ParseInt(s.kv[args[0]].val, 10, 64)
	}
	cur++
	s.kv[args[0]] = kvItem{val: strconv.FormatInt(cur, 10)}
	return intResp(cur)
}

func (s *Server) cmdZAdd(args []string) string {
	if len(args) < 3 {
		return errResp("wrong number of args")
	}
	key := args[0]
	s.mu.Lock()
	defer s.mu.Unlock()
	var added int64
	for i := 1; i+1 < len(args); i += 2 {
		sc, err := strconv.ParseFloat(args[i], 64)
		if err != nil {
			continue
		}
		mem := args[i+1]
		list := s.zsets[key]
		found := false
		for idx := range list {
			if list[idx].member == mem {
				list[idx].score = sc
				found = true
				break
			}
		}
		if !found {
			list = append(list, zMember{score: sc, member: mem})
			added++
		}
		sort.Slice(list, func(a, b int) bool { return list[a].score < list[b].score })
		s.zsets[key] = list
	}
	return intResp(added)
}

func (s *Server) cmdZRangeByScore(args []string) string {
	if len(args) < 3 {
		return "*0\r\n"
	}
	minV, _ := parseScoreBound(args[1], -1e18)
	maxV, _ := parseScoreBound(args[2], 1e18)
	s.mu.Lock()
	defer s.mu.Unlock()
	var matched []string
	for _, m := range s.zsets[args[0]] {
		if m.score >= minV && m.score <= maxV {
			matched = append(matched, m.member)
		}
	}
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("*%d\r\n", len(matched)))
	for _, m := range matched {
		sb.WriteString(bulk(m))
	}
	return sb.String()
}

func (s *Server) cmdZRemRangeByScore(args []string) string {
	if len(args) < 3 {
		return intResp(0)
	}
	minV, _ := parseScoreBound(args[1], -1e18)
	maxV, _ := parseScoreBound(args[2], 1e18)
	s.mu.Lock()
	defer s.mu.Unlock()
	var kept []zMember
	var removed int64
	for _, m := range s.zsets[args[0]] {
		if m.score >= minV && m.score <= maxV {
			removed++
		} else {
			kept = append(kept, m)
		}
	}
	s.zsets[args[0]] = kept
	return intResp(removed)
}

func (s *Server) cmdZCard(args []string) string {
	if len(args) < 1 {
		return intResp(0)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return intResp(int64(len(s.zsets[args[0]])))
}

func parseScoreBound(s string, def float64) (float64, bool) {
	if s == "-inf" {
		return -1e18, true
	}
	if s == "+inf" || s == "inf" {
		return 1e18, true
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return def, false
	}
	return v, true
}

func (s *Server) getOrCreateStreamLocked(name string) *streamData {
	st, ok := s.streams[name]
	if !ok {
		st = &streamData{groups: make(map[string]*streamGroup)}
		s.streams[name] = st
	}
	return st
}

func (s *Server) cmdXAdd(args []string) string {
	if len(args) < 4 {
		return errResp("wrong number of args for XADD")
	}
	streamName := args[0]
	idx := 1
	maxLen := 10000
	for idx < len(args) {
		up := strings.ToUpper(args[idx])
		if up == "MAXLEN" {
			idx++
			if idx < len(args) && args[idx] == "~" {
				idx++
			}
			if idx < len(args) {
				if v, err := strconv.Atoi(args[idx]); err == nil && v > 0 {
					maxLen = v
				}
				idx++
			}
			continue
		}
		break
	}
	if idx >= len(args) {
		return errResp("missing stream id")
	}
	idArg := args[idx]
	idx++
	fields := args[idx:]
	if idArg == "*" {
		idArg = fmt.Sprintf("%d-%d", time.Now().UnixMilli(), s.seq.Add(1))
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.getOrCreateStreamLocked(streamName)
	st.entries = append(st.entries, streamEntry{id: idArg, fields: append([]string(nil), fields...)})
	if len(st.entries) > maxLen {
		trim := len(st.entries) - maxLen
		st.entries = st.entries[trim:]
		for _, grp := range st.groups {
			grp.lastIdx -= trim
			if grp.lastIdx < 0 {
				grp.lastIdx = 0
			}
		}
	}
	return bulk(idArg)
}

func (s *Server) cmdXGroup(args []string) string {
	if len(args) < 4 || !strings.EqualFold(args[0], "CREATE") {
		return simple("OK")
	}
	streamName, groupName, startID := args[1], args[2], args[3]
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.getOrCreateStreamLocked(streamName)
	if _, exists := st.groups[groupName]; exists {
		return "-BUSYGROUP Consumer Group name already exists\r\n"
	}
	startIdx := 0
	if startID == "$" {
		startIdx = len(st.entries)
	}
	st.groups[groupName] = &streamGroup{lastIdx: startIdx, pending: make(map[string]pendingEntry)}
	return simple("OK")
}

func (s *Server) cmdXReadGroup(args []string) string {
	// Format: XREADGROUP GROUP <group> <consumer> [COUNT <n>] [BLOCK <ms>] STREAMS <stream> <id>
	var groupName, consumerName string
	count := 32
	blockMS := 0
	var streamName, idArg string
	for i := 0; i < len(args); i++ {
		up := strings.ToUpper(args[i])
		switch up {
		case "GROUP":
			if i+2 < len(args) {
				groupName = args[i+1]
				consumerName = args[i+2]
				i += 2
			}
		case "COUNT":
			if i+1 < len(args) {
				if v, err := strconv.Atoi(args[i+1]); err == nil && v > 0 {
					count = v
				}
				i++
			}
		case "BLOCK":
			if i+1 < len(args) {
				if v, err := strconv.Atoi(args[i+1]); err == nil && v >= 0 {
					blockMS = v
				}
				i++
			}
		case "STREAMS":
			if i+2 < len(args) {
				streamName = args[i+1]
				idArg = args[i+2]
				i += 2
			}
		}
	}
	if streamName == "" || groupName == "" {
		return "*-1\r\n"
	}

	deadline := time.Now().Add(time.Duration(blockMS) * time.Millisecond)
	for {
		s.mu.Lock()
		st := s.getOrCreateStreamLocked(streamName)
		grp, ok := st.groups[groupName]
		if !ok {
			s.mu.Unlock()
			return "-NOGROUP No such consumer group\r\n"
		}
		var batch []streamEntry
		if idArg == ">" && grp.lastIdx < len(st.entries) {
			end := grp.lastIdx + count
			if end > len(st.entries) {
				end = len(st.entries)
			}
			batch = append([]streamEntry(nil), st.entries[grp.lastIdx:end]...)
			grp.lastIdx = end
			for _, entry := range batch {
				grp.pending[entry.id] = pendingEntry{consumer: consumerName, entry: entry}
			}
		} else if idArg != ">" {
			for id, pending := range grp.pending {
				if pending.consumer == consumerName && streamIDAfter(id, idArg) {
					batch = append(batch, pending.entry)
				}
			}
			sort.Slice(batch, func(i, j int) bool { return streamIDAfter(batch[j].id, batch[i].id) })
			if len(batch) > count {
				batch = batch[:count]
			}
		}
		s.mu.Unlock()

		if len(batch) > 0 {
			var sb strings.Builder
			sb.WriteString("*1\r\n*2\r\n")
			sb.WriteString(bulk(streamName))
			sb.WriteString(fmt.Sprintf("*%d\r\n", len(batch)))
			for _, e := range batch {
				sb.WriteString("*2\r\n")
				sb.WriteString(bulk(e.id))
				sb.WriteString(fmt.Sprintf("*%d\r\n", len(e.fields)))
				for _, f := range e.fields {
					sb.WriteString(bulk(f))
				}
			}
			return sb.String()
		}

		if idArg != ">" || blockMS <= 0 || time.Now().After(deadline) {
			return "*-1\r\n"
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func streamIDAfter(a, b string) bool {
	partsA, partsB := strings.SplitN(a, "-", 2), strings.SplitN(b, "-", 2)
	msA, _ := strconv.ParseInt(partsA[0], 10, 64)
	msB, _ := strconv.ParseInt(partsB[0], 10, 64)
	if msA != msB {
		return msA > msB
	}
	var seqA, seqB int64
	if len(partsA) == 2 {
		seqA, _ = strconv.ParseInt(partsA[1], 10, 64)
	}
	if len(partsB) == 2 {
		seqB, _ = strconv.ParseInt(partsB[1], 10, 64)
	}
	return seqA > seqB
}

func (s *Server) cmdXAck(args []string) string {
	if len(args) < 3 {
		return errResp("wrong number of arguments for XACK")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.streams[args[0]]
	if st == nil || st.groups[args[1]] == nil {
		return intResp(0)
	}
	grp := st.groups[args[1]]
	var count int64
	for _, id := range args[2:] {
		if _, ok := grp.pending[id]; ok {
			delete(grp.pending, id)
			count++
		}
	}
	return intResp(count)
}

func (s *Server) cmdXLen(args []string) string {
	if len(args) < 1 {
		return intResp(0)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	st, ok := s.streams[args[0]]
	if !ok {
		return intResp(0)
	}
	return intResp(int64(len(st.entries)))
}
