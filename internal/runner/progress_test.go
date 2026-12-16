package runner

import (
	"os"
	"path/filepath"
	"testing"
)

func TestJTLTailCounterIncrementalWithBOMAndPartialLines(t *testing.T) {
	jtlPath := filepath.Join(t.TempDir(), "live.jtl")
	c := newJTLTailCounter()

	// File does not exist yet: should return 0 without error.
	s, e, err := c.Poll(jtlPath)
	if err != nil || s != 0 || e != 0 {
		t.Fatalf("missing file Poll = (%d,%d,%v)", s, e, err)
	}

	// Write UTF-8 BOM + header + 1 complete row + 1 partial row without trailing newline.
	part1 := "\xEF\xBB\xBFtimeStamp,elapsed,label,responseCode,success\n" +
		"1700000000000,12,GET /,200,true\n" +
		"1700000000100,25,GET /err,500,"
	if err := os.WriteFile(jtlPath, []byte(part1), 0o600); err != nil {
		t.Fatal(err)
	}

	s, e, err = c.Poll(jtlPath)
	if err != nil {
		t.Fatal(err)
	}
	if s != 1 || e != 0 {
		t.Fatalf("after part1 = (%d,%d), want (1,0)", s, e)
	}

	// Flush remainder of second row + third failing row.
	f, err := os.OpenFile(jtlPath, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("false\n1700000000200,18,GET /ok,200,true\n"); err != nil {
		f.Close()
		t.Fatal(err)
	}
	f.Close()

	s, e, err = c.Poll(jtlPath)
	if err != nil {
		t.Fatal(err)
	}
	if s != 3 || e != 1 {
		t.Fatalf("after part2 = (%d,%d), want (3,1)", s, e)
	}
}
