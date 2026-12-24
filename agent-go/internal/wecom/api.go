package wecom

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"sync"
	"time"
)

type APIClient struct {
	CorpID  string
	AgentID int
	Secret  string

	httpClient *http.Client
	mu         sync.Mutex
	token      string
	tokenExp   time.Time
}

func NewAPIClient(corpID string, agentID int, secret string) *APIClient {
	return &APIClient{
		CorpID:     corpID,
		AgentID:    agentID,
		Secret:     secret,
		httpClient: &http.Client{Timeout: 15 * time.Second},
	}
}

func (a *APIClient) getAccessToken() (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.token != "" && time.Now().Before(a.tokenExp) {
		return a.token, nil
	}
	u := fmt.Sprintf("https://qyapi.weixin.qq.com/cgi-bin/gettoken?corpid=%s&corpsecret=%s",
		url.QueryEscape(a.CorpID), url.QueryEscape(a.Secret))
	resp, err := a.httpClient.Get(u)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	var parsed struct {
		ErrCode     int    `json:"errcode"`
		ErrMsg      string `json:"errmsg"`
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return "", err
	}
	if parsed.ErrCode != 0 || parsed.AccessToken == "" {
		return "", fmt.Errorf("wecom gettoken err %d: %s", parsed.ErrCode, parsed.ErrMsg)
	}
	a.token = parsed.AccessToken
	ttl := time.Duration(parsed.ExpiresIn-300) * time.Second
	if ttl < time.Minute {
		ttl = time.Minute
	}
	a.tokenExp = time.Now().Add(ttl)
	return a.token, nil
}

func (a *APIClient) postJSON(endpoint string, payload any) error {
	tok, err := a.getAccessToken()
	if err != nil {
		return err
	}
	raw, _ := json.Marshal(payload)
	u := fmt.Sprintf("https://qyapi.weixin.qq.com/cgi-bin/%s?access_token=%s", endpoint, url.QueryEscape(tok))
	resp, err := a.httpClient.Post(u, "application/json", bytes.NewReader(raw))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	var parsed struct {
		ErrCode int    `json:"errcode"`
		ErrMsg  string `json:"errmsg"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return err
	}
	if parsed.ErrCode != 0 {
		return fmt.Errorf("wecom %s err %d: %s", endpoint, parsed.ErrCode, parsed.ErrMsg)
	}
	return nil
}

func (a *APIClient) SendText(toUser, content string) error {
	return a.postJSON("message/send", map[string]any{
		"touser":  toUser,
		"msgtype": "text",
		"agentid": a.AgentID,
		"text":    map[string]string{"content": content},
	})
}

func (a *APIClient) UploadMedia(mediaType, filename string, data []byte) (string, error) {
	tok, err := a.getAccessToken()
	if err != nil {
		return "", err
	}
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	part, err := mw.CreateFormFile("media", filename)
	if err != nil {
		return "", err
	}
	if _, err := part.Write(data); err != nil {
		return "", err
	}
	_ = mw.Close()

	u := fmt.Sprintf("https://qyapi.weixin.qq.com/cgi-bin/media/upload?access_token=%s&type=%s",
		url.QueryEscape(tok), url.QueryEscape(mediaType))
	resp, err := a.httpClient.Post(u, mw.FormDataContentType(), &body)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	var parsed struct {
		ErrCode int    `json:"errcode"`
		ErrMsg  string `json:"errmsg"`
		MediaID string `json:"media_id"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return "", err
	}
	if parsed.ErrCode != 0 || parsed.MediaID == "" {
		return "", fmt.Errorf("wecom media/upload err %d: %s", parsed.ErrCode, parsed.ErrMsg)
	}
	return parsed.MediaID, nil
}

func (a *APIClient) SendImage(toUser, filename string, pngBytes []byte) error {
	mediaID, err := a.UploadMedia("image", filename, pngBytes)
	if err != nil {
		return err
	}
	return a.postJSON("message/send", map[string]any{
		"touser":  toUser,
		"msgtype": "image",
		"agentid": a.AgentID,
		"image":   map[string]string{"media_id": mediaID},
	})
}

func (a *APIClient) SendFile(toUser, filename string, fileBytes []byte) error {
	mediaID, err := a.UploadMedia("file", filename, fileBytes)
	if err != nil {
		return err
	}
	return a.postJSON("message/send", map[string]any{
		"touser":  toUser,
		"msgtype": "file",
		"agentid": a.AgentID,
		"file":    map[string]string{"media_id": mediaID},
	})
}

func (a *APIClient) DownloadMedia(mediaID string) ([]byte, string, error) {
	tok, err := a.getAccessToken()
	if err != nil {
		return nil, "", err
	}
	u := fmt.Sprintf("https://qyapi.weixin.qq.com/cgi-bin/media/get?access_token=%s&media_id=%s",
		url.QueryEscape(tok), url.QueryEscape(mediaID))
	resp, err := a.httpClient.Get(u)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 20<<20))
	if err != nil {
		return nil, "", err
	}
	return data, resp.Header.Get("Content-Type"), nil
}
