package service

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// museVideoRequest 是提交到 muse2api /v1/videos/generations 的请求体。
type museVideoRequest struct {
	Prompt         string `json:"prompt"`
	Model          string `json:"model,omitempty"`
	Size           string `json:"size,omitempty"`
	Duration       int    `json:"duration,omitempty"`
	VideoMode      string `json:"video_mode,omitempty"`
	AspectRatio    string `json:"aspect_ratio,omitempty"`
	Resolution     string `json:"resolution,omitempty"`
	Extra          string `json:"extra,omitempty"`
	Image          any    `json:"image,omitempty"`
	Images         []any  `json:"images,omitempty"`
	Videos         []any  `json:"videos,omitempty"`
	Audios         []any  `json:"audios,omitempty"`
	Files          []any  `json:"files,omitempty"`
	ImageURL       any    `json:"image_url,omitempty"`
	ReferenceImage string `json:"reference_image,omitempty"`
}

// museVideoTaskResp 是提交后和轮询时都返回的结构。
type museVideoTaskResp struct {
	ID       string         `json:"id"`
	TaskID   string         `json:"task_id"`
	Status   string         `json:"status"`
	Progress int            `json:"progress"`
	Error    *museTaskError `json:"error"`
	Output   *museOutput    `json:"output"`
	Video    *museOutput    `json:"video"`
	Result   *museOutput    `json:"result"`
	URL      string         `json:"url"`
}

type museOutput struct {
	URL string `json:"url"`
}

type museTaskError struct {
	Message string `json:"message"`
}

func (t museVideoTaskResp) taskID() string {
	if t.ID != "" {
		return t.ID
	}
	return t.TaskID
}

func (t museVideoTaskResp) resultURL() string {
	if t.Output != nil && t.Output.URL != "" {
		return t.Output.URL
	}
	if t.URL != "" {
		return t.URL
	}
	if t.Video != nil && t.Video.URL != "" {
		return t.Video.URL
	}
	if t.Result != nil {
		return t.Result.URL
	}
	return ""
}

// museClient 是轻量 HTTP 客户端，对接 muse2api。
type museClient struct {
	baseURL string
	apiKey  string
	http    *http.Client
}

func newMuseClient(baseURL, apiKey string) *museClient {
	return &museClient{
		baseURL: strings.TrimRight(baseURL, "/"),
		apiKey:  apiKey,
		http:    &http.Client{Timeout: 30 * time.Second},
	}
}

func (c *museClient) submitVideo(ctx context.Context, req museVideoRequest) (museVideoTaskResp, error) {
	data, err := json.Marshal(req)
	if err != nil {
		return museVideoTaskResp{}, err
	}
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/v1/videos/generations", bytes.NewReader(data))
	if err != nil {
		return museVideoTaskResp{}, err
	}
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Authorization", "Bearer "+c.apiKey)
	resp, err := c.http.Do(r)
	if err != nil {
		return museVideoTaskResp{}, fmt.Errorf("muse2api 连接失败: %w", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusAccepted {
		return museVideoTaskResp{}, fmt.Errorf("muse2api 返回错误 %d: %s", resp.StatusCode, string(body))
	}
	var task museVideoTaskResp
	if err := json.Unmarshal(body, &task); err != nil {
		return museVideoTaskResp{}, fmt.Errorf("muse2api 响应解析失败: %w", err)
	}
	return task, nil
}

func (c *museClient) queryVideo(ctx context.Context, taskID string) (museVideoTaskResp, error) {
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/v1/videos/generations/"+taskID, nil)
	if err != nil {
		return museVideoTaskResp{}, err
	}
	r.Header.Set("Authorization", "Bearer "+c.apiKey)
	resp, err := c.http.Do(r)
	if err != nil {
		return museVideoTaskResp{}, fmt.Errorf("muse2api 轮询失败: %w", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return museVideoTaskResp{}, fmt.Errorf("muse2api 轮询错误 %d: %s", resp.StatusCode, string(body))
	}
	var task museVideoTaskResp
	if err := json.Unmarshal(body, &task); err != nil {
		return museVideoTaskResp{}, fmt.Errorf("muse2api 轮询响应解析失败: %w", err)
	}
	return task, nil
}

func (c *museClient) fetchBytes(ctx context.Context, url string) ([]byte, error) {
	// url 可能是相对路径，拼上 baseURL
	if len(url) > 0 && url[0] == '/' {
		url = c.baseURL + url
	}
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	r.Header.Set("Authorization", "Bearer "+c.apiKey)
	resp, err := c.http.Do(r)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("下载视频失败 %d", resp.StatusCode)
	}
	return io.ReadAll(resp.Body)
}
