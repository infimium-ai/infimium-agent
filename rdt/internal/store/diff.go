package store

import "strings"

type PatchHunk struct {
	OldStart int      `json:"oldStart"`
	OldLines int      `json:"oldLines"`
	NewStart int      `json:"newStart"`
	NewLines int      `json:"newLines"`
	Lines    []string `json:"lines"`
}

type StructuredPatchResult struct {
	OldFileName string      `json:"oldFileName"`
	NewFileName string      `json:"newFileName"`
	OldHeader   string      `json:"oldHeader"`
	NewHeader   string      `json:"newHeader"`
	Hunks       []PatchHunk `json:"hunks"`
}

// StructuredPatch computes a bounded unified diff matching the JS `diff` package JSON shape.
func StructuredPatch(oldFile, newFile, oldText, newText string, contextLines int) *StructuredPatchResult {
	if contextLines <= 0 {
		contextLines = 3
	}
	oldLines := splitLinesNonEmpty(oldText)
	newLines := splitLinesNonEmpty(newText)
	if len(oldLines)*len(newLines) > 25_000_000 {
		return nil
	}

	type op struct {
		kind byte // ' ', '-', '+'
		line string
		oldN int
		newN int
	}

	// Trim common prefix and suffix for speed
	prefix := 0
	for prefix < len(oldLines) && prefix < len(newLines) && oldLines[prefix] == newLines[prefix] {
		prefix++
	}
	suffix := 0
	for suffix < len(oldLines)-prefix && suffix < len(newLines)-prefix &&
		oldLines[len(oldLines)-1-suffix] == newLines[len(newLines)-1-suffix] {
		suffix++
	}

	midOld := oldLines[prefix : len(oldLines)-suffix]
	midNew := newLines[prefix : len(newLines)-suffix]
	if len(midOld)*len(midNew) > 4_000_000 {
		return nil
	}

	// LCS DP on the differing middle slice
	m, n := len(midOld), len(midNew)
	dp := make([][]int, m+1)
	for i := range dp {
		dp[i] = make([]int, n+1)
	}
	for i := m - 1; i >= 0; i-- {
		for j := n - 1; j >= 0; j-- {
			if midOld[i] == midNew[j] {
				dp[i][j] = dp[i+1][j+1] + 1
			} else if dp[i+1][j] >= dp[i][j+1] {
				dp[i][j] = dp[i+1][j]
			} else {
				dp[i][j] = dp[i][j+1]
			}
		}
	}

	var ops []op
	for i := 0; i < prefix; i++ {
		ops = append(ops, op{' ', oldLines[i], i + 1, i + 1})
	}
	i, j := 0, 0
	for i < m && j < n {
		if midOld[i] == midNew[j] {
			ops = append(ops, op{' ', midOld[i], prefix + i + 1, prefix + j + 1})
			i++
			j++
		} else if dp[i+1][j] >= dp[i][j+1] {
			ops = append(ops, op{'-', midOld[i], prefix + i + 1, prefix + j + 1})
			i++
		} else {
			ops = append(ops, op{'+', midNew[j], prefix + i + 1, prefix + j + 1})
			j++
		}
	}
	for i < m {
		ops = append(ops, op{'-', midOld[i], prefix + i + 1, prefix + j + 1})
		i++
	}
	for j < n {
		ops = append(ops, op{'+', midNew[j], prefix + i + 1, prefix + j + 1})
		j++
	}
	for k := 0; k < suffix; k++ {
		oi := len(oldLines) - suffix + k
		ni := len(newLines) - suffix + k
		ops = append(ops, op{' ', oldLines[oi], oi + 1, ni + 1})
	}

	// Group changed regions with contextLines
	hunks := []PatchHunk{}
	idx := 0
	for idx < len(ops) {
		if ops[idx].kind == ' ' {
			idx++
			continue
		}
		start := max(0, idx-contextLines)
		end := idx
		for end < len(ops) {
			if ops[end].kind != ' ' {
				end++
				continue
			}
			// Check if another change occurs within 2*contextLines
			nextChange := -1
			for look := end; look < len(ops) && look <= end+2*contextLines; look++ {
				if ops[look].kind != ' ' {
					nextChange = look
					break
				}
			}
			if nextChange >= 0 {
				end = nextChange
			} else {
				end = min(len(ops), end+contextLines)
				break
			}
		}
		h := PatchHunk{
			OldStart: ops[start].oldN,
			NewStart: ops[start].newN,
			Lines:    make([]string, 0, end-start),
		}
		for k := start; k < end; k++ {
			h.Lines = append(h.Lines, string(ops[k].kind)+ops[k].line)
			if ops[k].kind != '+' {
				h.OldLines++
			}
			if ops[k].kind != '-' {
				h.NewLines++
			}
		}
		hunks = append(hunks, h)
		idx = end
	}

	return &StructuredPatchResult{
		OldFileName: oldFile,
		NewFileName: newFile,
		Hunks:       hunks,
	}
}

func splitLinesNonEmpty(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}
