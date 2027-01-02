package ask

import (
	"fmt"
	"io"
	"sync"
	"time"
)

// progress prints the steps of an answer and, on a live terminal, the time that
// has passed below them, so that a long answer does not look like a stuck one.
type progress struct {
	out  io.Writer
	live bool // out is a terminal that shows the running time

	mu      sync.Mutex
	started time.Time
	drawn   bool // the running time stands on the last line
	paused  bool // the answer is being printed
}

const clearLine = "\r\x1b[K"

// run shows the running time until the returned function is called.
func (p *progress) run() (stop func()) {
	p.started = time.Now()
	if !p.live {
		return func() {}
	}
	ticker, done := time.NewTicker(time.Second), make(chan struct{})
	go func() {
		for {
			select {
			case <-ticker.C:
				p.mu.Lock()
				p.draw()
				p.mu.Unlock()
			case <-done:
				return
			}
		}
	}()
	return func() {
		ticker.Stop()
		close(done)
		p.pause()
	}
}

func (p *progress) draw() {
	if p.paused {
		return
	}
	fmt.Fprintf(p.out, "%s  Working, %s", clearLine, elapsed(time.Since(p.started)))
	p.drawn = true
}

func (p *progress) erase() {
	if p.drawn {
		fmt.Fprint(p.out, clearLine)
		p.drawn = false
	}
}

// line prints one line that stays.
func (p *progress) line(text string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.erase()
	p.paused = false
	fmt.Fprintln(p.out, text)
	if p.live {
		p.draw()
	}
}

// pause leaves the terminal to the answer until the next line.
func (p *progress) pause() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.erase()
	p.paused = true
}

func elapsed(d time.Duration) string {
	seconds := int(d.Seconds())
	if seconds < 60 {
		return fmt.Sprintf("%d s", seconds)
	}
	return fmt.Sprintf("%d min %d s", seconds/60, seconds%60)
}
