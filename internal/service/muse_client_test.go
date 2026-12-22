package service

import (
	"encoding/json"
	"testing"
)

func TestMuseVideoTaskResponseSupportsMuseResultShapes(t *testing.T) {
	tests := []struct {
		name    string
		payload string
		taskID  string
		url     string
	}{
		{
			name:    "legacy output",
			payload: `{"id":"task-output","status":"completed","output":{"url":"/v1/media/output.mp4"}}`,
			taskID:  "task-output",
			url:     "/v1/media/output.mp4",
		},
		{
			name:    "top level task id and url",
			payload: `{"task_id":"task-url","status":"completed","url":"/v1/media/url.mp4"}`,
			taskID:  "task-url",
			url:     "/v1/media/url.mp4",
		},
		{
			name:    "video result",
			payload: `{"id":"task-video","status":"completed","video":{"url":"/v1/media/video.mp4"}}`,
			taskID:  "task-video",
			url:     "/v1/media/video.mp4",
		},
		{
			name:    "result object",
			payload: `{"task_id":"task-result","status":"completed","result":{"url":"/v1/media/result.mp4"}}`,
			taskID:  "task-result",
			url:     "/v1/media/result.mp4",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var response museVideoTaskResp
			if err := json.Unmarshal([]byte(test.payload), &response); err != nil {
				t.Fatal(err)
			}
			if got := response.taskID(); got != test.taskID {
				t.Fatalf("taskID() = %q, want %q", got, test.taskID)
			}
			if got := response.resultURL(); got != test.url {
				t.Fatalf("resultURL() = %q, want %q", got, test.url)
			}
		})
	}
}

func TestMuseVideoRequestIncludesNewUpstreamFields(t *testing.T) {
	request := museVideoRequest{
		Prompt:      "test",
		Model:       "muse-video-2.0",
		Duration:    30,
		VideoMode:   "edit",
		AspectRatio: "9:16",
		Resolution:  "720p",
		Extra:       "extra",
		Images:      []any{"data:image/png;base64,abc"},
		Videos:      []any{"/v1/media/reference.mp4"},
		Audios:      []any{"/v1/media/reference.wav"},
	}
	data, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	var encoded map[string]any
	if err := json.Unmarshal(data, &encoded); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"video_mode", "aspect_ratio", "resolution", "extra", "images", "videos", "audios"} {
		if _, ok := encoded[key]; !ok {
			t.Fatalf("request JSON missing %q: %s", key, data)
		}
	}
}

func TestNormalizeMuseVideoDuration(t *testing.T) {
	tests := []struct {
		input int
		want  int
	}{
		{input: 0, want: 0},
		{input: 1, want: 4},
		{input: 4, want: 4},
		{input: 30, want: 30},
		{input: 60, want: 30},
	}
	for _, test := range tests {
		if got := normalizeMuseVideoDuration(test.input); got != test.want {
			t.Fatalf("normalizeMuseVideoDuration(%d) = %d, want %d", test.input, got, test.want)
		}
	}
}
