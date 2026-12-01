package scheduler

import (
	"encoding/xml"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// JUnitResult 用例级统计。
type JUnitResult struct {
	Tests    int `json:"tests"`
	Failures int `json:"failures"`
	Errors   int `json:"errors"`
	Skipped  int `json:"skipped"`
}

type junitCase struct {
	Failure *struct{} `xml:"failure"`
	Error   *struct{} `xml:"error"`
	Skipped *struct{} `xml:"skipped"`
}

type junitSuite struct {
	Suites []junitSuite `xml:"testsuite"`
	Cases  []junitCase  `xml:"testcase"`
}

func isJUnit(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	b := make([]byte, 4096)
	n, _ := io.ReadFull(f, b)
	return strings.Contains(string(b[:n]), "<testsuite")
}

func (s junitSuite) count(r *JUnitResult) {
	for _, c := range s.Cases {
		r.Tests++
		switch {
		case c.Failure != nil:
			r.Failures++
		case c.Error != nil:
			r.Errors++
		case c.Skipped != nil:
			r.Skipped++
		}
	}
	for _, sub := range s.Suites {
		sub.count(r)
	}
}

// ParseJUnit 解析一个 JUnit XML（testsuites / testsuite 都支持）。
func ParseJUnit(b []byte) (*JUnitResult, error) {
	var root junitSuite
	if err := xml.Unmarshal(b, &root); err != nil {
		return nil, err
	}
	r := &JUnitResult{}
	root.count(r)
	return r, nil
}

// ParseJUnitDir 汇总目录下所有 JUnit XML；没有返回 nil。
func ParseJUnitDir(dir string) *JUnitResult {
	var total *JUnitResult
	_ = filepath.Walk(dir, func(p string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() || !strings.EqualFold(filepath.Ext(p), ".xml") || !isJUnit(p) {
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return nil
		}
		r, err := ParseJUnit(b)
		if err != nil {
			return nil
		}
		if total == nil {
			total = &JUnitResult{}
		}
		total.Tests += r.Tests
		total.Failures += r.Failures
		total.Errors += r.Errors
		total.Skipped += r.Skipped
		return nil
	})
	return total
}
