package indexer

import (
	"errors"
	"regexp"
	"strings"

	"github.com/infimium-ai/infimium-agent/rdt/internal/util"
)

var leadingIndentRe = regexp.MustCompile(`^[\t ]*`)

type EncodedSourceWindow struct {
	Body          string `json:"body"`
	Encoding      string `json:"encoding"`
	RemovedIndent string `json:"removedIndent"`
	IndentedLines []int  `json:"indentedLines"`
	RawBodySha256 string `json:"rawBodySha256"`
}

func EncodeSourceWindow(raw string) EncodedSourceWindow {
	lines := strings.Split(raw, "\n")
	var meaningful []string
	for _, line := range lines {
		if strings.TrimSpace(line) != "" {
			meaningful = append(meaningful, line)
		}
	}
	removedIndent := ""
	if len(meaningful) > 0 {
		removedIndent = leadingIndentRe.FindString(meaningful[0])
	}
	for _, line := range meaningful {
		for removedIndent != "" && !strings.HasPrefix(line, removedIndent) {
			removedIndent = removedIndent[:len(removedIndent)-1]
		}
	}
	indentedLines := []int{}
	outLines := make([]string, len(lines))
	for i, line := range lines {
		if removedIndent != "" && strings.HasPrefix(line, removedIndent) {
			indentedLines = append(indentedLines, i)
			outLines[i] = line[len(removedIndent):]
		} else {
			outLines[i] = line
		}
	}
	return EncodedSourceWindow{
		Body:          strings.Join(outLines, "\n"),
		Encoding:      "common-indent-v1",
		RemovedIndent: removedIndent,
		IndentedLines: indentedLines,
		RawBodySha256: util.SHA256String(raw),
	}
}

func DecodeSourceWindow(win EncodedSourceWindow) (string, error) {
	if win.Encoding != "common-indent-v1" {
		return "", errors.New("Unsupported source window encoding.")
	}
	indices := make(map[int]bool, len(win.IndentedLines))
	for _, idx := range win.IndentedLines {
		indices[idx] = true
	}
	lines := strings.Split(win.Body, "\n")
	out := make([]string, len(lines))
	for i, line := range lines {
		if indices[i] {
			out[i] = win.RemovedIndent + line
		} else {
			out[i] = line
		}
	}
	raw := strings.Join(out, "\n")
	if util.SHA256String(raw) != win.RawBodySha256 {
		return "", errors.New("Source window integrity mismatch.")
	}
	return raw, nil
}
