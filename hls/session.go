// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package hls

import (
	"context"
	"errors"
	"fmt"
	"image"
	"sync"
	"time"
)

const (
	maxHeld       = 2 // segments with the host: one being written, one fetched ahead
	maxTries      = 4
	retryDelay    = time.Second // doubles after each try
	minRefresh    = time.Second
	stallAfter    = 30 * time.Second
	failAfter     = 5 * time.Minute
	minTotal      = 30 * time.Second
	openGap       = 300 * time.Millisecond // between two streams, however fast a key repeats
	drainPatience = 10 * time.Second
	clockSlack    = 500 * time.Millisecond // between two reports of a position
	maxCommands   = 64
)

var (
	// ErrRefused, wrapped by Fetch, says that asking again cannot help.
	ErrRefused = errors.New("not allowed by this profile")

	errStopped = errors.New("the stream stopped responding")
	errEmpty   = errors.New("the server sent an empty segment")
	errNoMedia = errors.New("the stream has no media")
)

// RequestKind says what a Request is for.
type RequestKind int

const (
	PlaylistRequest RequestKind = iota
	SegmentRequest              // a segment, an init segment or a key
)

// Request is one thing the session wants fetched.
type Request struct {
	URL   string
	Kind  RequestKind
	Range Range
	Limit int64         // bytes
	Total time.Duration // for the whole of a segment; it may be slow but steady
}

// Response is a whole body. URL is where it came from, after redirects.
type Response struct {
	URL  string
	Body []byte
}

// Stream takes the bytes of one stream. Write blocks while the helper has
// enough, and fails once Open has made another.
type Stream interface {
	Write(context.Context, []byte) (int, error)
	End() error
}

// Status is what the helper says about a stream.
type Status struct {
	Stream    Stream
	Position  time.Duration
	Loading   bool // no picture yet, so Position means nothing
	Buffering bool
	Ended     bool // everything written has been shown
	Err       string
}

// Phase is what a stream is doing.
type Phase int

const (
	Loading   Phase = iota
	Playing         //
	Buffering       // the helper ran out of media
	Stalled         // nothing has arrived for some time; still trying
	Paused          //
	Ended           // a recording can still be stepped back into
	Failed          // see State.Err
)

func (p Phase) String() string {
	return [...]string{"loading", "playing", "buffering", "stalled", "paused", "ended", "failed"}[p]
}

// State is what the reader is told, in whole seconds. Position and Duration are
// for recordings.
type State struct {
	Phase              Phase
	Live               bool
	Position, Duration time.Duration
	Played             time.Duration // how much has been shown, for a stream without a position
	Buffered           time.Duration // held for after the position
	Width, Height      int           // of the quality being played; 0 when unknown
	Best               image.Point   // the size of the best quality, whichever is being played; zero when unknown
	Seeks              int           // how many calls of Seek this comes after
	Err                error
}

// Config is how a session reaches the world. Fetch is called from several
// goroutines, everything else from Run's.
type Config struct {
	Fetch        func(context.Context, Request) (Response, error)
	Open         func() (Stream, error) // a new stream, paused, in place of any other
	Play         func(bool) error       // starts or pauses the current stream
	Notify       func(State)            // must not block
	Height       func() int             // of the picture on screen, in pixels
	SegmentLimit int64
}

// Session plays one stream. Run owns all of its state; the other methods leave
// a message and return.
type Session struct {
	cfg  Config
	wake chan struct{} // capacity 1

	mu       sync.Mutex
	commands []func()
	status   *Status

	// The rest belongs to Run.
	wg        sync.WaitGroup
	lists     chan listResult
	fetched   chan fetchResult
	written   chan writeResult
	quality   *chooser // nil when there is no choice
	variant   Variant  // whose playlist list is
	moving    bool     // to quality.now(): its playlist has been asked for
	forced    bool     // because variant is of no use
	live      bool
	placed    bool   // next has been chosen
	next      uint64 // the segment to fetch next
	list      *Media
	origin    time.Duration // when the playlist's first segment plays, on the session's clock
	listedAt  time.Time
	refreshAt time.Time
	refreshed int // refreshes running: 0 or 1
	listFails int
	older     int    // playlists in a row that end before next
	newest    uint64 // the end of the longest playlist so far
	recheck   bool   // trust no address until the next playlist
	misses    int    // live segments in a row that were gone before they were here
	jump      bool   // go to the live edge with the next playlist

	held        []*job // in order; all but the last are fetched
	fetching    bool
	end         time.Duration // of the last segment fetched
	cancelFetch context.CancelFunc
	secrets     secrets
	hungry      time.Time // media has been wanted since; zero when it is not

	current *epoch
	opened  time.Time
	shown   bool // some stream has had a picture
	paused  bool
	pos     time.Duration
	played  time.Duration
	lastErr error
	told    *State
	seeks   int
}

// job is one segment on its way to the helper.
type job struct {
	seg     Segment
	from    string        // the live playlist that numbered it
	at      time.Duration // when it plays, on the session's clock
	init    []byte        // for the start of a stream
	body    []byte
	ready   bool
	writing bool
	tries   int
	began   time.Time // the latest try
	retryAt time.Time
}

// epoch is one byte stream. A stream cannot go back or change its shape, so
// some changes need another.
type epoch struct {
	stream    Stream
	cancel    context.CancelFunc
	queue     chan *job // closed when the stream is to end
	disc      uint64    // of all its segments
	init      *Init     // and the init segment they need
	from      string    // and the live playlist that listed them
	base      time.Duration
	first     time.Duration // the position of its first picture
	started   bool
	finishing bool
	ended     bool
	buffering bool
	moved     time.Time // when its position last changed
	position  time.Duration
}

type listResult struct {
	from  Variant
	began time.Time
	media *Media
	err   error
}

type fetchResult struct {
	job     *job
	body    []byte
	secrets secrets
	took    time.Duration
	err     error
}

type writeResult struct {
	epoch *epoch
	job   *job
	err   error
}

// New reads the playlist the reader opened. Its errors are final: nothing has
// been asked for yet, and nothing would change them.
func New(cfg Config, first Response) (*Session, error) {
	p, err := Parse(first.Body, first.URL)
	if err != nil {
		return nil, err
	}
	s := &Session{cfg: cfg, wake: make(chan struct{}, 1), lists: make(chan listResult, 1), fetched: make(chan fetchResult, 1), written: make(chan writeResult, 1), live: true}
	if p.Media == nil {
		vs := usable(p.Variants)
		if len(vs) == 0 {
			return nil, errAudioOnly
		}
		s.quality = newChooser(vs)
		return s, nil
	}
	s.variant = Variant{URL: first.URL}
	s.adopt(p.Media, time.Now())
	return s, nil
}

// Status passes on what the helper said. It does not block.
func (s *Session) Status(st Status) {
	s.mu.Lock()
	if old := s.status; old != nil && old.Stream == st.Stream {
		st.Ended = st.Ended || old.Ended
		if st.Err == "" {
			st.Err = old.Err
		}
	}
	s.status = &st
	s.mu.Unlock()
	s.poke()
}

// Pause stops or resumes playback.
func (s *Session) Pause(on bool) { s.do(func() { s.pause(on) }) }

// Step moves a recording by about d. A live stream has nowhere to step to.
func (s *Session) Step(d time.Duration) { s.do(func() { s.step(d) }) }

// Seek goes to a position in a recording: to the segment that holds it, since a
// stream can only begin with a whole one. It reports whether the session has
// taken the call, and will count it in State.Seeks.
func (s *Session) Seek(to time.Duration) bool {
	return s.do(func() {
		s.seeks++
		s.seek(to)
	})
}

// Live goes to the live edge, and resumes if paused.
func (s *Session) Live() {
	s.do(func() {
		if s.live && s.placed && !s.over() {
			s.jump = true
			s.refreshAt = s.listedAt.Add(minRefresh)
		}
	})
}

func (s *Session) do(f func()) (taken bool) {
	s.mu.Lock()
	if taken = len(s.commands) < maxCommands; taken {
		s.commands = append(s.commands, f)
	}
	s.mu.Unlock()
	s.poke()
	return taken
}

func (s *Session) poke() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// Run plays until ctx ends or the stream fails, and leaves no goroutine or
// request behind. The end of a recording is not the end of Run, because the
// reader may step back into it.
func (s *Session) Run(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	defer s.wg.Wait()
	defer cancel()
	if s.quality != nil {
		s.quality.start(s.cfg.Height())
		s.moving = true
	}
	for {
		if err := s.turn(ctx); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			s.tell(State{Phase: Failed, Live: s.live, Position: s.pos, Err: err})
			return err
		}
		s.tell(s.state(time.Now()))
		timer := time.NewTimer(s.pace(time.Now()))
		var err error
		select {
		case <-ctx.Done():
			err = ctx.Err()
		case <-timer.C:
		case <-s.wake:
		case r := <-s.lists:
			err = s.onList(r)
		case r := <-s.fetched:
			err = s.onFetched(r)
		case r := <-s.written:
			err = s.onWritten(r)
		}
		timer.Stop()
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			s.tell(State{Phase: Failed, Live: s.live, Position: s.pos, Err: err})
			return err
		}
	}
}

// turn does everything that can be done now.
func (s *Session) turn(ctx context.Context) error {
	if err := s.receive(); err != nil {
		return err
	}
	now := time.Now()
	s.retire(now)
	if err := s.feed(ctx, now); err != nil {
		return err
	}
	if s.refreshed == 0 && s.wantsList() && !now.Before(s.refreshAt) {
		s.refresh(ctx, now)
	}
	if err := s.fetchNext(ctx, now); err != nil {
		return err
	}
	if s.over() && !s.shown && s.current == nil {
		return errNoMedia
	}
	return s.starve(now)
}

// pace is how long nothing will happen by itself. Whole seconds are counted
// elsewhere, so it is never longer than one.
func (s *Session) pace(now time.Time) time.Duration {
	d := time.Second
	if s.refreshed == 0 && s.wantsList() {
		d = min(d, s.refreshAt.Sub(now))
	}
	if j := s.pending(); j != nil && !s.fetching {
		d = min(d, j.retryAt.Sub(now))
	}
	if s.current == nil && len(s.held) > 0 && s.held[0].ready {
		d = min(d, s.opened.Add(openGap).Sub(now))
	}
	return max(d, 10*time.Millisecond)
}

func (s *Session) receive() error {
	s.mu.Lock()
	commands, st := s.commands, s.status
	s.commands, s.status = nil, nil
	s.mu.Unlock()
	if e := s.current; st != nil && e != nil && st.Stream == e.stream {
		if st.Err != "" {
			return errors.New(st.Err)
		}
		if !st.Loading {
			// The helper says 0 for a position that it does not know yet. The
			// next one can be the time in the recording, which nobody has
			// played: the first picture was there.
			unknown := e.started && e.position == 0 && st.Position > time.Since(e.moved)+clockSlack
			if !e.started || unknown {
				e.started, e.first, e.position, e.moved, s.shown = true, st.Position, st.Position, time.Now(), true
			}
			s.played += max(st.Position-e.position, 0)
			if st.Position != e.position {
				e.position, e.moved = st.Position, time.Now()
			}
			s.pos = e.base + max(st.Position-e.first, 0)
		}
		e.buffering, e.ended = st.Buffering, e.ended || st.Ended
	}
	for _, f := range commands {
		f()
	}
	return nil
}

func (s *Session) pause(on bool) {
	if s.paused == on {
		return
	}
	s.paused = on
	if e := s.current; e != nil {
		e.moved = time.Now()
		s.lastPlay(s.cfg.Play(!on))
	}
	if !on && s.live && s.list != nil && !s.list.Ended && time.Since(s.listedAt) > s.list.Target {
		s.recheck = true // its next refresh is long due
	}
}

// lastPlay drops the error of a pause or resume on purpose: it fails only when
// the helper is gone, and the next write says so.
func (s *Session) lastPlay(error) {}

// cut leaves what is being played for the segment seq. The old stream goes on
// until there is something to show in its place.
func (s *Session) cut(seq uint64) {
	if s.cancelFetch != nil {
		s.cancelFetch()
	}
	if s.current != nil {
		s.current.cancel()
		s.current = nil
	}
	s.held = nil // but not hungry: only media ends a stall
	s.next, s.placed, s.older = seq, true, 0
	if i, ok := s.index(seq); ok {
		s.pos = s.origin + s.list.Segments[i].Start
		s.end = s.pos
	}
}

// index finds a sequence number in the playlist.
func (s *Session) index(seq uint64) (int, bool) {
	if s.list == nil || len(s.list.Segments) == 0 {
		return 0, false
	}
	first := s.list.Segments[0].Seq
	if seq < first || seq-first >= uint64(len(s.list.Segments)) {
		return 0, false
	}
	return int(seq - first), true
}

// complete says that every segment there will ever be has been fetched.
func (s *Session) complete() bool {
	if s.list == nil || !s.list.Ended || s.pending() != nil {
		return false
	}
	_, more := s.index(s.next)
	return !more
}

// over says that all of it has been played, too.
func (s *Session) over() bool { return s.complete() && len(s.held) == 0 && s.current == nil }

// pending is the segment being fetched or waiting to be tried again.
func (s *Session) pending() *job {
	if n := len(s.held); n > 0 && !s.held[n-1].ready {
		return s.held[n-1]
	}
	return nil
}

// dry says that the reader is waiting for the next segment.
func (s *Session) dry() bool {
	e := s.current
	return !s.paused && (e == nil || !e.started || e.buffering)
}

// starve notices that media is wanted and none comes.
func (s *Session) starve(now time.Time) error {
	switch {
	case s.paused, s.complete(), s.pending() == nil && len(s.held) == maxHeld:
		s.hungry = time.Time{}
	case s.hungry.IsZero():
		s.hungry = now
	case now.Sub(s.hungry) >= failAfter:
		if s.lastErr != nil {
			return fmt.Errorf("%w: %w", errStopped, s.lastErr)
		}
		return errStopped
	}
	return nil
}

func (s *Session) stalled(now time.Time) bool {
	limit := stallAfter
	if s.list != nil { // a new segment comes only every target duration
		limit = max(limit, 2*s.list.Target)
	}
	return !s.hungry.IsZero() && now.Sub(s.hungry) >= limit
}

func (s *Session) state(now time.Time) State {
	st := State{Live: s.live, Position: s.pos.Truncate(time.Second), Played: s.played.Truncate(time.Second), Width: s.variant.Width, Height: s.variant.Height, Seeks: s.seeks}
	if s.quality != nil {
		st.Best = s.quality.size
	}
	st.Buffered = max(s.end-s.pos, 0).Truncate(time.Second)
	if !s.live && s.list != nil {
		st.Duration = length(s.list).Truncate(time.Second)
	}
	switch e := s.current; {
	case s.over():
		st.Phase, st.Position = Ended, st.Duration
	case s.paused:
		st.Phase = Paused
	case s.stalled(now):
		st.Phase = Stalled
	case !s.shown:
		st.Phase = Loading
	case e == nil || !e.started || e.buffering:
		st.Phase = Buffering
	default:
		st.Phase = Playing
	}
	return st
}

func (s *Session) tell(st State) {
	if s.live {
		st.Position = 0 // it has none, and would only cause notifications
	}
	if s.told == nil || *s.told != st {
		s.told = &st
		s.cfg.Notify(st)
	}
}

// fetchNext starts the next request for media, if one is wanted.
func (s *Session) fetchNext(ctx context.Context, now time.Time) error {
	if s.fetching || s.recheck || s.moving || !s.placed {
		return nil
	}
	j := s.pending()
	if j == nil {
		if len(s.held) == maxHeld {
			return nil
		}
		i, ok := s.index(s.next)
		for ; ok && s.list.Segments[i].Gap; i, ok = s.index(s.next) {
			s.next++
		}
		if !ok {
			return nil
		}
		if s.quality != nil {
			if to := s.choose(s.list.Segments[i], now); to != s.quality.cur {
				s.moveTo(to, false)
				return nil
			}
		}
		j = &job{seg: s.list.Segments[i], at: s.origin + s.list.Segments[i].Start}
		if s.live {
			j.from = s.variant.URL
		}
		s.held = append(s.held, j)
		s.next++
	} else {
		if now.Before(j.retryAt) {
			return nil
		}
		if _, listed := s.index(j.seg.Seq); s.live && !listed && len(s.list.Segments) > 0 {
			if s.goLive(); s.leave() {
				s.refreshAt = now
			}
			return nil
		}
	}
	fctx, cancel := context.WithCancel(ctx)
	s.fetching, s.cancelFetch, j.began = true, cancel, now
	total, known := max(minTotal, 3*s.list.Target), s.secrets
	s.wg.Go(func() {
		defer cancel()
		began := time.Now()
		body, learned, err := gather(fctx, s.cfg.Fetch, j.seg, known, s.cfg.SegmentLimit, total)
		s.fetched <- fetchResult{job: j, body: body, secrets: learned, took: time.Since(began), err: err}
	})
	return nil
}

func (s *Session) onFetched(r fetchResult) error {
	s.fetching, s.secrets = false, r.secrets
	j := r.job
	if j != s.pending() {
		return nil // cut away while it was being fetched
	}
	if r.err == nil {
		j.init, j.body, j.ready = r.secrets.body, r.body, true
		s.hungry, s.lastErr, s.end, s.misses = time.Time{}, nil, j.at+j.seg.Duration, 0
		if s.quality != nil {
			s.quality.measured(len(r.body), r.took, j.seg.Duration)
		}
		return nil
	}
	s.lastErr = r.err
	if s.tooSlow(j, r.took) {
		s.drop(j)
		return nil
	}
	if j.tries++; j.tries < maxTries && !final(r.err) {
		j.retryAt = time.Now().Add(retryDelay << (j.tries - 1))
		return nil
	}
	if s.leave() {
		s.drop(j)
		return nil
	}
	switch {
	case final(r.err), !s.live && s.dry():
		return r.err
	case !s.live: // nothing may be left out, but there is time
		j.retryAt = time.Now().Add(retryDelay << (maxTries - 2))
	default:
		s.held = s.held[:len(s.held)-1]
	}
	return nil
}

// drop gives up the pending job, so that the same segment is fetched again
// from another quality.
func (s *Session) drop(j *job) {
	s.cancelFetch()
	s.held = s.held[:len(s.held)-1]
	s.next = j.seg.Seq
}

// feed gives the helper the next segment, in a new stream if there is none.
func (s *Session) feed(ctx context.Context, now time.Time) error {
	if len(s.held) == 0 {
		if e := s.current; e != nil && !e.finishing && s.complete() {
			e.finish()
		}
		return nil
	}
	j := s.held[0]
	if !j.ready || j.writing || (s.current != nil && s.current.finishing) {
		return nil
	}
	if s.current != nil && s.current.drains(j) {
		s.current.finish()
		return nil
	}
	if s.current == nil {
		if now.Before(s.opened.Add(openGap)) {
			return nil
		}
		if err := s.open(ctx, j); err != nil {
			return err
		}
	} else {
		j.init = nil // the stream has it
	}
	j.writing = true
	s.current.queue <- j
	return nil
}

func (s *Session) open(ctx context.Context, j *job) error {
	stream, err := s.cfg.Open()
	if err != nil {
		return err
	}
	if !s.paused {
		s.lastPlay(s.cfg.Play(true))
	}
	ctx, cancel := context.WithCancel(ctx)
	e := &epoch{stream: stream, cancel: cancel, queue: make(chan *job, 1), base: j.at, moved: time.Now(), disc: j.seg.Disc, init: j.seg.Init, from: j.from}
	s.current, s.opened, s.pos = e, time.Now(), j.at
	s.wg.Go(func() { s.write(ctx, e) })
	return nil
}

// write is the epoch's goroutine: Stream.Write blocks for as long as the
// helper has enough.
func (s *Session) write(ctx context.Context, e *epoch) {
	defer e.cancel()
	for {
		select {
		case <-ctx.Done():
			return
		case j, ok := <-e.queue:
			var err error
			if ok {
				for _, part := range [][]byte{j.init, j.body} {
					if err == nil && len(part) > 0 {
						_, err = e.stream.Write(ctx, part)
					}
				}
			} else {
				err = e.stream.End()
			}
			select {
			case s.written <- writeResult{e, j, err}:
			case <-ctx.Done():
				return
			}
			if !ok || err != nil {
				return
			}
		}
	}
}

func (s *Session) onWritten(r writeResult) error {
	if r.epoch != s.current {
		return nil
	}
	if r.err != nil {
		return r.err
	}
	if r.job != nil {
		s.held = s.held[1:]
	}
	return nil
}

// finish lets the helper play what it has and then report the end.
func (e *epoch) finish() {
	e.finishing = true
	e.moved = time.Now()
	close(e.queue)
}

// retire forgets a stream that has been played to its end.
func (s *Session) retire(now time.Time) {
	e := s.current
	if e == nil {
		return
	}
	stuck := e.finishing && !s.paused && now.Sub(e.moved) >= drainPatience
	if !e.ended && !stuck {
		return
	}
	e.cancel()
	s.current = nil
	if len(s.held) > 0 && s.held[0].writing { // the helper gave up in the middle of it
		s.held = s.held[1:]
	}
}

func length(m *Media) time.Duration {
	if len(m.Segments) == 0 {
		return 0
	}
	last := m.Segments[len(m.Segments)-1]
	return last.Start + last.Duration
}
