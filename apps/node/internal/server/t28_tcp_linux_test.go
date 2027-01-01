//go:build linux

package server

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	t28TCPObjectBytes = 1 << 20
	t28TCPRounds      = 20
)

type t28TCPPart struct {
	start int
	end   int
}

type t28TCPRound struct {
	streams int
	parts   []t28TCPPart
	ready   chan struct{}
	err     error
}

type t28TCPSource struct {
	listener     net.Listener
	payload      []byte
	host         string
	expectedHTTP bool

	mu     sync.Mutex
	rounds map[int]*t28TCPRound

	modeMu     sync.Mutex
	modeSet    bool
	actualHTTP bool

	active   sync.Map
	handlers sync.WaitGroup
	stop     chan struct{}
	done     chan struct{}

	errOnce sync.Once
	errCh   chan error
}

type t28TCPResult struct {
	bps       int64
	firstByte []int64
	finished  time.Time
	err       error
}

type t28TCPPath struct {
	name     string
	endpoint string
}

func t28MeasureTCP(t *testing.T, via func(origin string) string) {
	t.Helper()
	if via == nil {
		t.Fatal("missing Xray TCP adapter")
	}
	deadline := time.Now().Add(t28Timeout)
	if testDeadline, ok := t.Deadline(); ok && testDeadline.Before(deadline) {
		deadline = testDeadline
	}
	httpMode := os.Getenv("ICESLAB_T28_HTTP") == "1"
	source := t28StartTCPSource(t, httpMode)
	defer source.close(t)
	origin := source.listener.Addr().String()
	host, _, err := net.SplitHostPort(origin)
	if err != nil || host != t28Loopback {
		t.Fatal("TCP origin is not loopback")
	}
	viaOrigin := via(origin)
	t28RequireLoopbackEndpoint(t, viaOrigin, origin)

	paths := []t28TCPPath{
		{name: "direct", endpoint: origin},
		{name: "xray", endpoint: viaOrigin},
	}
	round := 1
	for pass := 0; pass < 2; pass++ {
		pathOrder := paths
		streamOrder := []int{1, 4}
		if pass%2 == 1 {
			pathOrder = []t28TCPPath{paths[1], paths[0]}
			streamOrder = []int{4, 1}
		}
		for _, item := range pathOrder {
			for _, streams := range streamOrder {
				t28RunTCPRound(t, source, item.name, item.endpoint, round, streams, deadline, httpMode)
				round++
			}
		}
	}
	directBPS := map[int][]int64{1: nil, 4: nil}
	xrayBPS := map[int][]int64{1: nil, 4: nil}
	directFirst := map[int][]int64{1: nil, 4: nil}
	xrayFirst := map[int][]int64{1: nil, 4: nil}
	for i := 0; i < t28TCPRounds; i++ {
		pathOrder := paths
		streamOrder := []int{1, 4}
		if i%2 == 1 {
			pathOrder = []t28TCPPath{paths[1], paths[0]}
			streamOrder = []int{4, 1}
		}
		for _, item := range pathOrder {
			for _, streams := range streamOrder {
				result := t28RunTCPRound(t, source, item.name, item.endpoint, round, streams, deadline, httpMode)
				round++
				if item.name == "direct" {
					directBPS[streams] = append(directBPS[streams], result.bps)
					directFirst[streams] = append(directFirst[streams], result.firstByte...)
				} else {
					xrayBPS[streams] = append(xrayBPS[streams], result.bps)
					xrayFirst[streams] = append(xrayFirst[streams], result.firstByte...)
				}
			}
		}
	}
	t28PrintTCPSummary("direct", 1, directBPS[1], directFirst[1])
	t28PrintTCPSummary("direct", 4, directBPS[4], directFirst[4])
	t28PrintTCPSummary("xray", 1, xrayBPS[1], xrayFirst[1])
	t28PrintTCPSummary("xray", 4, xrayBPS[4], xrayFirst[4])
	actualHTTP, ok := source.confirmedMode()
	if !ok {
		t.Fatal("T28 TCP origin did not confirm a request mode")
	}
	if actualHTTP {
		fmt.Println("T28 MODE http")
	} else {
		fmt.Println("T28 MODE short")
	}
}

func t28StartTCPSource(t *testing.T, expectedHTTP bool) *t28TCPSource {
	t.Helper()
	listener, err := net.Listen("tcp4", net.JoinHostPort(t28Loopback, "0"))
	if err != nil {
		t.Fatal("TCP origin listen: ", err)
	}
	payload := make([]byte, t28TCPObjectBytes)
	for i := range payload {
		payload[i] = byte((i*31 + i/251 + 7) % 251)
	}
	source := &t28TCPSource{
		listener:     listener,
		payload:      payload,
		host:         listener.Addr().String(),
		expectedHTTP: expectedHTTP,
		rounds:       make(map[int]*t28TCPRound),
		stop:         make(chan struct{}),
		done:         make(chan struct{}),
		errCh:        make(chan error, 1),
	}
	go source.serve()
	return source
}

func (s *t28TCPSource) serve() {
	defer close(s.done)
	for {
		conn, err := s.listener.Accept()
		if err != nil {
			select {
			case <-s.stop:
				return
			default:
				s.report(err)
				return
			}
		}
		s.active.Store(conn, struct{}{})
		s.handlers.Add(1)
		go s.handle(conn)
	}
}

func (s *t28TCPSource) handle(conn net.Conn) {
	defer s.handlers.Done()
	defer s.active.Delete(conn)
	if err := conn.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		s.report(err)
		_ = conn.Close()
		return
	}
	reader := bufio.NewReader(conn)
	header, err := reader.ReadString('\n')
	if err != nil {
		s.report(err)
		_ = conn.Close()
		return
	}
	httpMode := strings.HasPrefix(header, "GET ")
	if httpMode != s.expectedHTTP {
		s.report(fmt.Errorf("TCP origin request mode mismatch"))
		_ = conn.Close()
		return
	}
	s.modeMu.Lock()
	if s.modeSet && s.actualHTTP != httpMode {
		s.modeMu.Unlock()
		s.report(fmt.Errorf("TCP origin request mode changed"))
		_ = conn.Close()
		return
	}
	s.modeSet = true
	s.actualHTTP = httpMode
	s.modeMu.Unlock()
	round, streams, start, end, err := s.parseTCPHeader(reader, header, httpMode)
	if err != nil {
		s.report(err)
		_ = conn.Close()
		return
	}
	s.mu.Lock()
	current, ok := s.rounds[round]
	if !ok {
		current = &t28TCPRound{streams: streams, ready: make(chan struct{})}
		s.rounds[round] = current
	}
	if current.streams != streams || len(current.parts) >= streams {
		s.mu.Unlock()
		s.report(fmt.Errorf("TCP origin duplicate or mismatched round"))
		_ = conn.Close()
		return
	}
	current.parts = append(current.parts, t28TCPPart{start: start, end: end})
	if len(current.parts) == streams {
		parts := append([]t28TCPPart(nil), current.parts...)
		sort.Slice(parts, func(i, j int) bool { return parts[i].start < parts[j].start })
		cursor := 0
		for _, part := range parts {
			if part.start != cursor {
				current.err = fmt.Errorf("TCP origin range overlap or gap")
				break
			}
			cursor = part.end
		}
		if current.err == nil && cursor != len(s.payload) {
			current.err = fmt.Errorf("TCP origin incomplete range")
		}
		close(current.ready)
	}
	ready := current.ready
	s.mu.Unlock()
	select {
	case <-ready:
	case <-time.After(10 * time.Second):
		s.report(fmt.Errorf("TCP origin overlap barrier timeout"))
		_ = conn.Close()
		return
	}
	s.mu.Lock()
	roundErr := current.err
	s.mu.Unlock()
	if roundErr != nil {
		s.report(roundErr)
		_ = conn.Close()
		return
	}
	if err := conn.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		s.report(err)
		_ = conn.Close()
		return
	}
	if httpMode {
		response := fmt.Sprintf(
			"HTTP/1.1 206 Partial Content\r\nContent-Range: bytes %d-%d/%d\r\nContent-Length: %d\r\nConnection: close\r\n\r\n",
			start, end-1, len(s.payload), end-start,
		)
		if _, err := io.WriteString(conn, response); err != nil {
			s.report(err)
			_ = conn.Close()
			return
		}
	}
	if _, err := conn.Write(s.payload[start:end]); err != nil {
		s.report(err)
	}
	_ = conn.Close()
}

func (s *t28TCPSource) confirmedMode() (bool, bool) {
	s.modeMu.Lock()
	defer s.modeMu.Unlock()
	return s.actualHTTP, s.modeSet
}

func (s *t28TCPSource) parseTCPHeader(reader *bufio.Reader, first string, httpMode bool) (int, int, int, int, error) {
	if httpMode {
		if first != "GET /object HTTP/1.1\r\n" {
			return 0, 0, 0, 0, fmt.Errorf("TCP origin HTTP request line is invalid")
		}
		headers := make(map[string]string, 5)
		for {
			line, err := reader.ReadString('\n')
			if err != nil {
				return 0, 0, 0, 0, fmt.Errorf("TCP origin HTTP headers: %w", err)
			}
			if line == "\r\n" {
				break
			}
			line = strings.TrimSuffix(line, "\n")
			line = strings.TrimSuffix(line, "\r")
			name, value, ok := strings.Cut(line, ":")
			if !ok {
				return 0, 0, 0, 0, fmt.Errorf("TCP origin HTTP header is invalid")
			}
			name = strings.ToLower(strings.TrimSpace(name))
			value = strings.TrimSpace(value)
			switch name {
			case "host", "range", "x-round", "x-streams", "connection":
			default:
				return 0, 0, 0, 0, fmt.Errorf("TCP origin HTTP header is unexpected")
			}
			if _, exists := headers[name]; exists {
				return 0, 0, 0, 0, fmt.Errorf("TCP origin HTTP header is duplicated")
			}
			headers[name] = value
		}
		if len(headers) != 5 || headers["host"] != s.host || !strings.EqualFold(headers["connection"], "close") {
			return 0, 0, 0, 0, fmt.Errorf("TCP origin HTTP headers do not match")
		}
		round, err := strconv.Atoi(headers["x-round"])
		if err != nil {
			return 0, 0, 0, 0, fmt.Errorf("TCP origin HTTP round: %w", err)
		}
		streams, err := strconv.Atoi(headers["x-streams"])
		if err != nil {
			return 0, 0, 0, 0, fmt.Errorf("TCP origin HTTP streams: %w", err)
		}
		rangeValue := headers["range"]
		prefix := "bytes="
		if !strings.HasPrefix(rangeValue, prefix) {
			return 0, 0, 0, 0, fmt.Errorf("TCP origin HTTP range is invalid")
		}
		bounds := strings.Split(strings.TrimPrefix(rangeValue, prefix), "-")
		if len(bounds) != 2 {
			return 0, 0, 0, 0, fmt.Errorf("TCP origin HTTP range is invalid")
		}
		start, err := strconv.Atoi(bounds[0])
		if err != nil {
			return 0, 0, 0, 0, fmt.Errorf("TCP origin HTTP range start: %w", err)
		}
		last, err := strconv.Atoi(bounds[1])
		if err != nil {
			return 0, 0, 0, 0, fmt.Errorf("TCP origin HTTP range end: %w", err)
		}
		end := last + 1
		if streams != 1 && streams != 4 || start < 0 || end <= start || end > len(s.payload) ||
			headers["range"] != fmt.Sprintf("bytes=%d-%d", start, end-1) {
			return 0, 0, 0, 0, fmt.Errorf("TCP origin HTTP range does not match")
		}
		return round, streams, start, end, nil
	}

	fields := strings.Fields(first)
	if len(fields) != 4 {
		return 0, 0, 0, 0, fmt.Errorf("TCP origin header fields: %d", len(fields))
	}
	values := make([]int, 4)
	for i := range values {
		value, err := strconv.Atoi(fields[i])
		if err != nil {
			return 0, 0, 0, 0, fmt.Errorf("TCP origin header value: %w", err)
		}
		values[i] = value
	}
	round, streams, start, end := values[0], values[1], values[2], values[3]
	if streams != 1 && streams != 4 || start < 0 || end <= start || end > len(s.payload) {
		return 0, 0, 0, 0, fmt.Errorf("TCP origin range is invalid")
	}
	return round, streams, start, end, nil
}

func (s *t28TCPSource) report(err error) {
	s.errOnce.Do(func() { s.errCh <- err })
}

func (s *t28TCPSource) close(t *testing.T) {
	close(s.stop)
	if err := s.listener.Close(); err != nil {
		t.Error("TCP origin close: ", err)
	}
	<-s.done
	s.active.Range(func(key, _ any) bool {
		_ = key.(net.Conn).Close()
		return true
	})
	s.handlers.Wait()
	select {
	case err := <-s.errCh:
		t.Error("TCP origin: ", err)
	default:
	}
}

func t28RunTCPRound(t *testing.T, source *t28TCPSource, path, endpoint string, round, streams int, deadline time.Time, httpMode bool) t28TCPResult {
	t.Helper()
	if time.Now().After(deadline) {
		t.Fatal("T28 TCP measurement deadline")
	}
	roundStarted := time.Now()
	parts := make([]t28TCPPart, streams)
	for i := range parts {
		parts[i] = t28TCPPart{
			start: i * len(source.payload) / streams,
			end:   (i + 1) * len(source.payload) / streams,
		}
	}
	results := make(chan t28TCPResult, streams)
	var wg sync.WaitGroup
	wg.Add(streams)
	for _, part := range parts {
		go func() {
			defer wg.Done()
			started := time.Now()
			conn, err := net.DialTimeout("tcp4", endpoint, 5*time.Second)
			if err != nil {
				results <- t28TCPResult{err: fmt.Errorf("%s TCP dial: %w", path, err)}
				return
			}
			if err := conn.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
				_ = conn.Close()
				results <- t28TCPResult{err: fmt.Errorf("%s TCP deadline: %w", path, err)}
				return
			}
			var header string
			if httpMode {
				header = fmt.Sprintf(
					"GET /object HTTP/1.1\r\nHost: %s\r\nRange: bytes=%d-%d\r\nX-Round: %d\r\nX-Streams: %d\r\nConnection: close\r\n\r\n",
					source.host, part.start, part.end-1, round, streams,
				)
			} else {
				header = fmt.Sprintf("%d %d %d %d\n", round, streams, part.start, part.end)
			}
			if _, err := io.WriteString(conn, header); err != nil {
				_ = conn.Close()
				results <- t28TCPResult{err: fmt.Errorf("%s TCP request: %w", path, err)}
				return
			}
			reader := bufio.NewReader(conn)
			first := make([]byte, 1)
			if _, err := io.ReadFull(reader, first); err != nil {
				_ = conn.Close()
				results <- t28TCPResult{err: fmt.Errorf("%s TCP first byte: %w", path, err)}
				return
			}
			firstByte := time.Since(started).Microseconds()
			if httpMode {
				if err := reader.UnreadByte(); err != nil {
					_ = conn.Close()
					results <- t28TCPResult{err: fmt.Errorf("%s HTTP response prefix: %w", path, err)}
					return
				}
				response, err := http.ReadResponse(reader, nil)
				if err != nil {
					_ = conn.Close()
					results <- t28TCPResult{err: fmt.Errorf("%s HTTP response: %w", path, err)}
					return
				}
				got := make([]byte, part.end-part.start)
				expectedRange := fmt.Sprintf("bytes %d-%d/%d", part.start, part.end-1, len(source.payload))
				if response.StatusCode != http.StatusPartialContent ||
					response.Header.Get("Content-Range") != expectedRange ||
					response.ContentLength != int64(len(got)) ||
					!response.Close {
					_ = response.Body.Close()
					_ = conn.Close()
					results <- t28TCPResult{err: fmt.Errorf("%s HTTP response headers mismatch", path)}
					return
				}
				if _, err := io.ReadFull(response.Body, got); err != nil {
					_ = response.Body.Close()
					_ = conn.Close()
					results <- t28TCPResult{err: fmt.Errorf("%s HTTP body: %w", path, err)}
					return
				}
				finished := time.Now()
				var extra [1]byte
				n, err := reader.Read(extra[:])
				if n != 0 || !errors.Is(err, io.EOF) {
					_ = response.Body.Close()
					_ = conn.Close()
					results <- t28TCPResult{err: fmt.Errorf("%s HTTP body has trailing data", path)}
					return
				}
				if err := response.Body.Close(); err != nil {
					_ = conn.Close()
					results <- t28TCPResult{err: fmt.Errorf("%s HTTP body close: %w", path, err)}
					return
				}
				if !bytes.Equal(got, source.payload[part.start:part.end]) {
					_ = conn.Close()
					results <- t28TCPResult{err: fmt.Errorf("%s HTTP payload mismatch", path)}
					return
				}
				_ = conn.Close()
				results <- t28TCPResult{
					bps:       int64(len(got)),
					firstByte: []int64{firstByte},
					finished:  finished,
				}
				return
			}
			got := make([]byte, part.end-part.start)
			got[0] = first[0]
			if _, err := io.ReadFull(reader, got[1:]); err != nil {
				_ = conn.Close()
				results <- t28TCPResult{err: fmt.Errorf("%s TCP body: %w", path, err)}
				return
			}
			finished := time.Now()
			var extra [1]byte
			n, err := reader.Read(extra[:])
			if n != 0 || !errors.Is(err, io.EOF) {
				_ = conn.Close()
				results <- t28TCPResult{err: fmt.Errorf("%s TCP body has trailing data", path)}
				return
			}
			if !bytes.Equal(got, source.payload[part.start:part.end]) {
				_ = conn.Close()
				results <- t28TCPResult{err: fmt.Errorf("%s TCP payload mismatch", path)}
				return
			}
			_ = conn.Close()
			results <- t28TCPResult{
				bps:       int64(len(got)),
				firstByte: []int64{firstByte},
				finished:  finished,
			}
		}()
	}
	wg.Wait()
	close(results)

	var firstByte []int64
	var totalBytes int64
	var finished time.Time
	for result := range results {
		if result.err != nil {
			t.Fatal(result.err)
		}
		firstByte = append(firstByte, result.firstByte...)
		totalBytes += result.bps
		if result.finished.After(finished) {
			finished = result.finished
		}
	}
	if totalBytes != int64(len(source.payload)) {
		t.Fatal("T28 TCP round transferred the wrong byte count")
	}
	if len(firstByte) != streams {
		t.Fatal("T28 TCP round did not record every first byte")
	}
	for _, value := range firstByte {
		if value <= 0 {
			t.Fatal("T28 TCP first-byte latency was not positive")
		}
	}
	elapsed := finished.Sub(roundStarted)
	if elapsed <= 0 {
		t.Fatal("T28 TCP round has no measurable duration")
	}
	return t28TCPResult{
		bps:       totalBytes * int64(time.Second) / int64(elapsed),
		firstByte: firstByte,
	}
}

func t28PrintTCPSummary(path string, streams int, bps, firstByte []int64) {
	if len(bps) != t28TCPRounds || len(firstByte) != t28TCPRounds*streams {
		panic("invalid T28 TCP sample count")
	}
	sort.Slice(bps, func(i, j int) bool { return bps[i] < bps[j] })
	sort.Slice(firstByte, func(i, j int) bool { return firstByte[i] < firstByte[j] })
	fmt.Printf("T28 TCP path=%s streams=%d rounds=%d bytes=%d median_Bps=%d p95_first_us=%d errors=0\n",
		path, streams, t28TCPRounds, t28TCPObjectBytes, t28Median(bps), t28NearestRank(firstByte, 95))
}

func t28Median(values []int64) int64 {
	if len(values) == 0 {
		panic("invalid T28 median sample count")
	}
	middle := len(values) / 2
	if len(values)%2 == 1 {
		return values[middle]
	}
	return (values[middle-1] + values[middle]) / 2
}

func t28NearestRank(values []int64, percentile int) int64 {
	index := (len(values)*percentile+99)/100 - 1
	if index < 0 || index >= len(values) {
		panic("invalid T28 nearest-rank percentile")
	}
	return values[index]
}
