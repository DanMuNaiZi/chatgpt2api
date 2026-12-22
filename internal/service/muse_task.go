package service

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/basketikun/chatgpt2api/internal/repository"
)

const (
	muséDefaultPollInterval = 8 * time.Second
	muséDefaultTimeout      = 600 * time.Second
	muséMaxPollInterval     = 20 * time.Second
)

// VideoRequest 是视频生成请求参数。
type VideoRequest struct {
	Prompt         string
	Model          string
	Size           string
	Duration       int
	VideoMode      string
	AspectRatio    string
	Resolution     string
	Extra          string
	Image          any
	Images         []any
	Videos         []any
	Audios         []any
	Files          []any
	ImageURL       any
	ReferenceImage string
	BaseURL        string
}

func (s *TaskService) SubmitVideo(ctx context.Context, identity Identity, request VideoRequest) (repository.Task, error) {
	if !s.config.Muse.Enabled || s.config.Muse.BaseURL == "" {
		return repository.Task{}, fmt.Errorf("视频生成未启用，请在 config.yaml 中配置 muse.enabled 和 muse.base_url")
	}
	now := time.Now().UTC()
	model := request.Model
	if model == "" {
		model = "muse-video-2.0"
	}
	item := repository.Task{
		OwnerID:   identity.ID,
		Title:     title(request.Prompt),
		Type:      "video_generation",
		Status:    "queued",
		Prompt:    request.Prompt,
		Model:     model,
		Size:      request.Size,
		CreatedAt: now,
		UpdatedAt: now,
	}
	item, err := s.repo.SaveTask(ctx, item)
	if err != nil {
		return item, err
	}
	go s.runVideo(identity, item, request)
	return item, nil
}

func normalizeMuseVideoDuration(duration int) int {
	if duration == 0 {
		return 0
	}
	if duration < 4 {
		return 4
	}
	if duration > 30 {
		return 30
	}
	return duration
}

func (s *TaskService) runVideo(identity Identity, task repository.Task, request VideoRequest) {
	ctx := context.Background()
	now := time.Now().UTC()
	task.Status, task.Progress, task.StartedAt, task.UpdatedAt = "running", "", &now, now
	s.repo.SaveTask(ctx, task)

	started := time.Now()

	client := newMuseClient(s.config.Muse.BaseURL, s.config.Muse.APIKey)

	// 提交生成任务
	submitted, err := client.submitVideo(ctx, museVideoRequest{
		Prompt:         request.Prompt,
		Model:          task.Model,
		Size:           request.Size,
		Duration:       normalizeMuseVideoDuration(request.Duration),
		VideoMode:      request.VideoMode,
		AspectRatio:    request.AspectRatio,
		Resolution:     request.Resolution,
		Extra:          request.Extra,
		Image:          request.Image,
		Images:         request.Images,
		Videos:         request.Videos,
		Audios:         request.Audios,
		Files:          request.Files,
		ImageURL:       request.ImageURL,
		ReferenceImage: request.ReferenceImage,
	})
	if err != nil {
		s.failVideoTask(ctx, task, started, err.Error())
		return
	}

	taskID := submitted.taskID()
	if taskID == "" {
		s.failVideoTask(ctx, task, started, "视频任务提交成功但未返回任务编号")
		return
	}
	timeout := muséDefaultTimeout
	if s.config.Muse.VideoRetDays > 0 {
		// 复用 VideoRetDays 仅做保留天数，timeout 固定
	}
	deadline := time.Now().Add(timeout)
	pollInterval := muséDefaultPollInterval

	// 轮询等待完成
	for {
		if time.Now().After(deadline) {
			s.failVideoTask(ctx, task, started, "视频生成超时（已超 "+strconv.Itoa(int(timeout.Seconds()))+" 秒）")
			return
		}
		time.Sleep(pollInterval)
		if pollInterval < muséMaxPollInterval {
			pollInterval += 2 * time.Second
		}

		status, err := client.queryVideo(ctx, taskID)
		if err != nil {
			s.failVideoTask(ctx, task, started, "轮询失败: "+err.Error())
			return
		}

		// 更新进度
		task.Progress = strconv.Itoa(status.Progress) + "%"
		task.UpdatedAt = time.Now().UTC()
		s.repo.SaveTask(ctx, task)

		switch status.Status {
		case "failed", "error":
			msg := "视频生成失败"
			if status.Error != nil && status.Error.Message != "" {
				msg = status.Error.Message
			}
			s.failVideoTask(ctx, task, started, msg)
			return
		case "succeeded", "completed", "success":
			videoURL := status.resultURL()
			if videoURL == "" {
				s.failVideoTask(ctx, task, started, "视频生成完成但无结果 URL")
				return
			}
			s.saveVideoResult(ctx, task, started, client, videoURL, request.BaseURL)
			return
		}
		// running / processing / queued — 继续等待
	}
}

func (s *TaskService) saveVideoResult(ctx context.Context, task repository.Task, started time.Time, client *museClient, videoURL string, baseURL string) {
	// 下载视频文件到统一 Muse 媒体目录，避免与号池媒体再保存一份。
	data, err := client.fetchBytes(ctx, videoURL)
	if err != nil {
		s.failVideoTask(ctx, task, started, "视频下载失败: "+err.Error())
		return
	}

	now := time.Now()
	ext := ".mp4"
	rel := filepath.ToSlash(filepath.Join(now.Format("2006"), now.Format("01"), now.Format("02"), "video_"+now.Format("150405")+"_"+strconv.FormatInt(task.ID, 10)+ext))
	mediaRoot := os.Getenv("MUSE2API_MEDIA_DIR")
	if mediaRoot == "" {
		mediaRoot = filepath.Join("data", "videos")
	}
	localPath := filepath.Join(mediaRoot, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(localPath), 0755); err != nil {
		s.failVideoTask(ctx, task, started, "创建目录失败: "+err.Error())
		return
	}
	if err := os.WriteFile(localPath, data, 0644); err != nil {
		s.failVideoTask(ctx, task, started, "保存视频失败: "+err.Error())
		return
	}

	// 注册到 files 表，kind=video
	apiBase := s.config.BaseURL
	if baseURL != "" {
		apiBase = baseURL
	}
	fileItem := repository.File{
		Path:        rel,
		Kind:        "video",
		Name:        filepath.Base(rel),
		Date:        now.Format("2006-01-02"),
		Size:        int64(len(data)),
		ContentType: "video/mp4",
		Storage:     "local",
		Local:       true,
		Model:       task.Model,
		CreatedAt:   now.Format("2006-01-02 15:04:05"),
	}
	s.repo.SaveFile(ctx, fileItem)

	// 保存 task result
	videoServeURL := trimRight(apiBase, "/") + "/videos/" + rel
	results := []repository.TaskResult{{
		TaskID:      task.ID,
		Position:    0,
		Type:        "video",
		Name:        filepath.Base(rel),
		URL:         videoServeURL,
		ContentType: "video/mp4",
		Size:        int64(len(data)),
	}}
	s.repo.ReplaceTaskResults(ctx, task.ID, results)

	ended := time.Now().UTC()
	dur := int(time.Since(started).Milliseconds())
	task.Status, task.Progress, task.EndedAt, task.UpdatedAt, task.DurationMS = "success", "", &ended, ended, &dur
	s.repo.SaveTask(ctx, task)
}

func (s *TaskService) failVideoTask(ctx context.Context, task repository.Task, started time.Time, msg string) {
	ended := time.Now().UTC()
	dur := int(time.Since(started).Milliseconds())
	task.Status, task.Error, task.Progress, task.EndedAt, task.UpdatedAt, task.DurationMS = "error", msg, "", &ended, ended, &dur
	s.repo.SaveTask(ctx, task)
}

// proxyVideoBytes 从外部 URL 获取视频（通用下载，不走 muse client auth）
func proxyVideoBytes(ctx context.Context, url string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	return io.ReadAll(resp.Body)
}

func trimRight(s, suffix string) string {
	for len(s) > 0 && s[len(s)-1:] == suffix {
		s = s[:len(s)-1]
	}
	return s
}
