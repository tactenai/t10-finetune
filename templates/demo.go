package templates

import (
	"bytes"
	"io/fs"
	"path"
	"sort"
)

// DemoDir is where a template keeps its demo conversations: JSONL files that import as drafts.
const DemoDir = "data/examples/demo"

// DemoFile is one file of a template's demo conversations.
type DemoFile struct {
	Name          string // its file name
	Conversations int    // its non-empty lines
	Data          []byte
}

// Demo is a template's demo conversations, by file name; none for a template without them.
func Demo(name string) ([]DemoFile, error) {
	src, err := FS(name)
	if err != nil {
		return nil, err
	}
	names, err := fs.Glob(src, DemoDir+"/*.jsonl")
	if err != nil {
		return nil, err
	}
	sort.Strings(names)
	var out []DemoFile
	for _, n := range names {
		b, err := fs.ReadFile(src, n)
		if err != nil {
			return nil, err
		}
		count := 0
		for _, l := range bytes.Split(b, []byte("\n")) {
			if len(bytes.TrimSpace(l)) > 0 {
				count++
			}
		}
		if count > 0 {
			out = append(out, DemoFile{Name: path.Base(n), Conversations: count, Data: b})
		}
	}
	return out, nil
}
