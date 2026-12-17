package workload

import (
	"bufio"
	"regexp"
	"strconv"
	"strings"
)

var (
	startedRE  = regexp.MustCompile(`^fetch\s+(\S+) \((\d+) of (\d+) bytes present\)`)
	progressRE = regexp.MustCompile(`^\s+(\d+) of (\d+) MiB`)
	doneRE     = regexp.MustCompile(`^ok\s+(\S+)`)
)

// Progress is where the download of one file stands.
type Progress struct {
	Path            string
	BytesDownloaded int64
	BytesTotal      int64
}

// ParseProgress reads the tail of a fetch Job's log (fetch-weights.sh prints `fetch <path> (<have> of <size> bytes present)` when it starts
// a file and `<n> of <m> MiB` once a minute) and returns the file being downloaded now, if any.
func ParseProgress(log string) (Progress, bool) {
	var cur Progress
	active := false
	sc := bufio.NewScanner(strings.NewReader(log))
	for sc.Scan() {
		line := sc.Text()
		if m := startedRE.FindStringSubmatch(line); m != nil {
			have, _ := strconv.ParseInt(m[2], 10, 64)
			total, _ := strconv.ParseInt(m[3], 10, 64)
			cur, active = Progress{Path: m[1], BytesDownloaded: have, BytesTotal: total}, true
		} else if m := progressRE.FindStringSubmatch(line); m != nil && active {
			done, _ := strconv.ParseInt(m[1], 10, 64)
			total, _ := strconv.ParseInt(m[2], 10, 64)
			cur.BytesDownloaded, cur.BytesTotal = done<<20, total<<20
		} else if m := doneRE.FindStringSubmatch(line); m != nil && m[1] == cur.Path {
			active = false
		}
	}
	return cur, active
}
