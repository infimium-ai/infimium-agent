package ollama

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestBPETokenizerExactParityWithHuggingFace(t *testing.T) {
	samples := []string{
		"Hello, world!",
		"<|im_start|>user\nPlan rate limiting for lib/api/client.dart (p95 <= 50ms)<|im_end|>\n<|im_start|>assistant\n<think>\n</think>\n{\"tasks\":[{\"id\":\"T1\"}]}",
		"CREATE POLICY \"users_select\" ON public.profiles FOR SELECT USING (auth.uid() = id);",
		"Unicode test: café 日本語 🚀 — em-dash\r\n\tindented  spaces",
	}

	cases := []struct {
		file     string
		expected [][]int
	}{
		{
			file: "qwen3-b968826d9c46dd6066d109eabc6255188de91218.json",
			expected: [][]int{
				{9707, 11, 1879, 0},
				{151644, 872, 198, 20485, 4379, 32894, 369, 3051, 10508, 25085, 6800, 320, 79, 24, 20, 2651, 220, 20, 15, 1011, 8, 151645, 198, 151644, 77091, 198, 151667, 198, 151668, 198, 4913, 24760, 66582, 307, 3252, 51, 16, 9207, 13989},
				{22599, 31640, 38264, 330, 4218, 13051, 1, 6197, 584, 2709, 7198, 4613, 19094, 62051, 320, 3242, 24874, 368, 284, 877, 1215},
				{33920, 1273, 25, 51950, 75402, 21894, 102819, 11162, 248, 222, 1959, 976, 1737, 988, 319, 197, 484, 15864, 220, 12621},
			},
		},
		{
			file: "qwen35-c202236235762e1c871ad0ccb60c8ee5ba337b9a.json",
			expected: [][]int{
				{9419, 11, 1814, 0},
				{248045, 846, 198, 19860, 4238, 31802, 364, 2953, 10195, 24290, 6586, 318, 79, 24, 20, 2564, 220, 20, 15, 977, 8, 248046, 198, 248045, 74455, 198, 248068, 198, 248069, 198, 4754, 23977, 64331, 306, 3147, 51, 16, 8934, 13587},
				{21898, 30601, 36996, 328, 4079, 12678, 1, 6004, 569, 2622, 6972, 4463, 18519, 59959, 318, 3137, 24085, 363, 283, 850, 1174},
				{32798, 1228, 25, 50203, 220, 247359, 10838, 248, 222, 1892, 945, 1676, 956, 317, 197, 474, 15397, 220, 12258},
			},
		},
	}

	tokDir := filepath.Join("..", "..", "data", "tokenizers")
	for _, tc := range cases {
		t.Run(tc.file, func(t *testing.T) {
			path := filepath.Join(tokDir, tc.file)
			data, err := os.ReadFile(path)
			if err != nil {
				t.Skipf("pinned tokenizer not cached at %s: %v", path, err)
			}
			tok, _, _, err := LoadBPETokenizer(data)
			if err != nil {
				t.Fatalf("LoadBPETokenizer failed: %v", err)
			}
			for i, sample := range samples {
				got := tok.Encode(sample)
				if !reflect.DeepEqual(got, tc.expected[i]) {
					t.Errorf("sample[%d] mismatch:\n got:  %v\n want: %v", i, got, tc.expected[i])
				}
			}
		})
	}
}
