package main

import (
	"encoding/json"
	"os"

	"github.com/anyproto/any-agents/internal/pureengine"
)

// recallTraceSink answers "why was this record (not) recalled?". With
// ANY_CONNECT_RECALL_TRACE=<file> set, every candidate of a prompt-time ranking is
// appended to that file as one JSON line with its evidence and verdict. It reads
// nothing from the server and writes nothing to a space; unset, it costs nothing.
func recallTraceSink(spaceID, prompt string) func(pureengine.RecallCandidate) {
	path := os.Getenv("ANY_CONNECT_RECALL_TRACE")
	if path == "" {
		return nil
	}
	return func(cand pureengine.RecallCandidate) {
		f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if err != nil {
			return
		}
		defer f.Close()
		line, err := json.Marshal(struct {
			Space  string `json:"space"`
			Prompt string `json:"prompt"`
			pureengine.RecallCandidate
		}{spaceID, prompt, cand})
		if err != nil {
			return
		}
		f.Write(append(line, '\n'))
	}
}
