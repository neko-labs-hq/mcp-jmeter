package runner

import (
	"encoding/csv"
	"io"
	"os"
	"strings"
)

// ProgressUpdate summarizes incremental JMeter execution progress from a live JTL file.
type ProgressUpdate struct {
	ElapsedSec float64
	Samples    int64
	Errors     int64
	ErrorPct   float64
	CurrentRPS float64
}

// jtlTailCounter incrementally counts completed CSV JTL lines using byte offsets.
type jtlTailCounter struct {
	offset       int64
	headerParsed bool
	successIdx   int
	samples      int64
	errors       int64
	partial      string
}

func newJTLTailCounter() *jtlTailCounter {
	return &jtlTailCounter{successIdx: -1}
}

// Poll reads any newly flushed complete lines from jtlPath and returns cumulative counts.
func (c *jtlTailCounter) Poll(jtlPath string) (samples, errors int64, err error) {
	f, err := os.Open(jtlPath)
	if err != nil {
		if os.IsNotExist(err) {
			return c.samples, c.errors, nil
		}
		return c.samples, c.errors, err
	}
	defer f.Close()

	st, err := f.Stat()
	if err != nil {
		return c.samples, c.errors, err
	}
	if st.Size() <= c.offset {
		return c.samples, c.errors, nil
	}
	if _, err := f.Seek(c.offset, io.SeekStart); err != nil {
		return c.samples, c.errors, err
	}
	buf, err := io.ReadAll(f)
	if err != nil {
		return c.samples, c.errors, err
	}
	c.offset += int64(len(buf))

	chunk := c.partial + string(buf)
	lastNL := strings.LastIndexByte(chunk, '\n')
	if lastNL < 0 {
		c.partial = chunk
		return c.samples, c.errors, nil
	}

	complete := chunk[:lastNL]
	c.partial = chunk[lastNL+1:]

	for _, line := range strings.Split(complete, "\n") {
		line = strings.TrimRight(line, "\r")
		if strings.TrimSpace(line) == "" {
			continue
		}
		if !c.headerParsed {
			line = strings.TrimPrefix(line, "\xEF\xBB\xBF")
			r := csv.NewReader(strings.NewReader(line))
			fields, cerr := r.Read()
			c.headerParsed = true
			if cerr == nil {
				for i, h := range fields {
					if strings.EqualFold(strings.TrimSpace(h), "success") {
						c.successIdx = i
						break
					}
				}
			}
			continue
		}

		c.samples++
		if c.successIdx >= 0 {
			r := csv.NewReader(strings.NewReader(line))
			fields, cerr := r.Read()
			if cerr == nil && c.successIdx < len(fields) {
				if !strings.EqualFold(strings.TrimSpace(fields[c.successIdx]), "true") {
					c.errors++
				}
			}
		}
	}
	return c.samples, c.errors, nil
}
