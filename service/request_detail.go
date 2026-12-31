package service

import (
	"bytes"
	"io"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

const (
	// maxPendingRequestDetails is how many finished requests may wait for the
	// database. More are not recorded.
	maxPendingRequestDetails = 500
	// requestDetailSavesAtOnce is how many of them are compressed and written at
	// the same time. The others leave the processors and the connections to the
	// requests of the users.
	requestDetailSavesAtOnce = 8
)

var (
	// pendingRequestDetails has an entry for each request that is not saved yet.
	pendingRequestDetails = make(chan struct{}, maxPendingRequestDetails)
	savingRequestDetails  = make(chan struct{}, requestDetailSavesAtOnce)
)

// RequestDetailRecorder records an API request for the detailed logs of its user
// (model.RequestDetail): the body as the client sent it, before request plugins
// change it, and the answer as the client gets it. It stands in front of the
// client's writer and passes everything on. Nothing that goes wrong here reaches
// the request.
type RequestDetailRecorder struct {
	gin.ResponseWriter
	*requestDetailRecord
}

// requestDetailRecord is what waits for the database once the request has ended.
// It is apart from the writer, which leads to the context of the request and so to
// its whole body: that is not counted in requestDetailMemory and must be free by
// then.
type requestDetailRecord struct {
	startedAt time.Time
	detail    model.RequestDetail
	request   chan requestDetailText // gets one, once the body was read
	held      atomic.Int64           // what requestDetailMemory has for both sides

	mu       sync.Mutex // guards the rest, and detail.Response*
	response mediaFreeText
	binary   bool
	ended    bool
}

// requestDetailText is one side of a request as it is saved.
type requestDetailText struct {
	text      []byte
	truncated bool
}

// BeginRequestDetail starts to record the request when root switched that on for
// its user, and returns nil for everybody else. It reads the body into the storage
// that all handlers use: they find the same body, or the same error, as when they
// are the first to read it.
func BeginRequestDetail(c *gin.Context) *RequestDetailRecorder {
	if c.Request.Method == http.MethodGet || c.Request.Method == http.MethodHead || !model.RequestDetailEnabled(c.GetInt("id")) {
		return nil
	}
	defer recoverRequestDetail()
	contentType := c.Request.Header.Get("Content-Type")
	recorder := &RequestDetailRecorder{ResponseWriter: c.Writer, requestDetailRecord: &requestDetailRecord{
		startedAt: time.Now(),
		request:   make(chan requestDetailText, 1),
		detail: model.RequestDetail{
			UserId: c.GetInt("id"), RequestId: c.GetString(common.RequestIdKey),
			Method: c.Request.Method, Path: c.Request.URL.Path, UserAgent: c.Request.UserAgent(),
			RequestType: mediaTypeOf(contentType),
		},
	}}
	recorder.response = mediaFreeText{limit: requestDetailLimit, held: &recorder.held}
	var body io.ReadCloser
	storage, err := common.GetBodyStorage(c)
	if err == nil {
		c.Request.Body = io.NopCloser(storage)
		// It stays readable when a request plugin puts another body in place of
		// this one, and when the request has ended.
		body, err = storage.NewReader()
	}
	if err != nil {
		// Too large, or the client left.
		recorder.detail.RequestSize = max(c.Request.ContentLength, 0)
		recorder.request <- requestDetailText{truncated: true}
	} else {
		recorder.detail.RequestSize = storage.Size()
		go func() {
			var read requestDetailText
			defer func() { recorder.request <- read }()
			defer recoverRequestDetail()
			defer body.Close()
			read = readRequestDetailBody(contentType, body, storage.Size(), &recorder.held)
		}()
	}
	c.Writer = recorder
	common.SetContextKey(c, constant.ContextKeyRequestDetail, recorder)
	return recorder
}

func recoverRequestDetail() {
	if recovered := recover(); recovered != nil {
		common.SysError(common.LogText("detailed logs: a request is not recorded or only in part: %v", recovered))
	}
}

func (r *RequestDetailRecorder) Write(data []byte) (int, error) {
	n, err := r.ResponseWriter.Write(data)
	r.note(r.Header(), data[:n])
	return n, err
}

func (r *RequestDetailRecorder) WriteString(text string) (int, error) {
	n, err := r.ResponseWriter.WriteString(text)
	r.note(r.Header(), []byte(text[:n]))
	return n, err
}

// Unwrap lets http.ResponseController reach the connection.
func (r *RequestDetailRecorder) Unwrap() http.ResponseWriter {
	return r.ResponseWriter
}

// note keeps what the client got.
func (r *RequestDetailRecorder) note(header http.Header, data []byte) {
	if len(data) == 0 {
		return
	}
	defer recoverRequestDetail()
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.ended {
		return
	}
	if r.detail.ResponseSize == 0 {
		r.detail.ResponseType = mediaTypeOf(header.Get("Content-Type"))
		r.binary = header.Get("Content-Encoding") != "" || !isText(r.detail.ResponseType, data)
	}
	r.detail.ResponseSize += int64(len(data))
	if !r.binary {
		_, _ = r.response.Write(data)
	}
}

// NoteRequestDetailEvent keeps an event that a Responses WebSocket sends for the
// request of c, in the form of an event stream.
func NoteRequestDetailEvent(c *gin.Context, event []byte) {
	recorder, recorded := common.GetContextKeyType[*RequestDetailRecorder](c, constant.ContextKeyRequestDetail)
	if !recorded {
		return
	}
	event = bytes.ReplaceAll(event, []byte("\n"), []byte("\ndata: "))
	recorder.note(http.Header{"Content-Type": {"text/event-stream"}}, bytes.Join([][]byte{[]byte("data: "), event, []byte("\n\n")}, nil))
}

// End saves the record in the background once the answer is written. modelName is
// "" when the gateway did not get to know it. A request that panicked is answered
// after this.
func (r *RequestDetailRecorder) End(c *gin.Context, modelName string, panicked bool) {
	defer recoverRequestDetail()
	r.mu.Lock()
	r.ended = true
	r.mu.Unlock()
	detail := &r.detail
	detail.CreatedAt = common.GetTimestamp()
	detail.DurationMs = time.Since(r.startedAt).Milliseconds()
	detail.TokenId, detail.TokenName = c.GetInt("token_id"), c.GetString("token_name")
	detail.ModelName = modelName
	detail.ChannelId = common.GetContextKeyInt(c, constant.ContextKeyChannelId)
	detail.ChannelType = common.GetContextKeyInt(c, constant.ContextKeyChannelType)
	detail.ChannelName = common.GetContextKeyString(c, constant.ContextKeyChannelName)
	// The writer in front of this one keeps the status of an error that only
	// followed keepalives: the client saw a 200 then.
	detail.StatusCode = c.Writer.Status()
	if panicked && !c.Writer.Written() {
		detail.StatusCode = http.StatusInternalServerError
	}
	detail.IsStream = common.GetContextKeyBool(c, constant.ContextKeyIsStream) || detail.ResponseType == "text/event-stream"
	if charged, ok := common.GetContextKeyType[*model.RecordConsumeLogParams](c, constant.ContextKeyConsumeLog); ok && charged != nil {
		detail.Billed, detail.Quota = true, int64(charged.Quota)
		detail.PromptTokens, detail.CompletionTokens = int64(charged.PromptTokens), int64(charged.CompletionTokens)
	}
	dropped := false
	select {
	case pendingRequestDetails <- struct{}{}:
	default:
		dropped = true
		common.SysError(common.LogText("detailed logs: request %s is not recorded, %d others wait for the database", detail.RequestId, maxPendingRequestDetails))
	}
	record := r.requestDetailRecord
	go func() {
		defer recoverRequestDetail()
		request := <-record.request // nothing adds to record.held from here on but save
		defer func() { requestDetailMemory.Add(-record.held.Load()) }()
		if dropped {
			return
		}
		defer func() { <-pendingRequestDetails }()
		savingRequestDetails <- struct{}{}
		defer func() { <-savingRequestDetails }()
		if err := record.save(request); err != nil {
			common.SysError(common.LogText("detailed logs: request %s is not recorded: %v", record.detail.RequestId, err))
		}
	}()
}

func (r *requestDetailRecord) save(request requestDetailText) error {
	response := r.response.finish()
	switch {
	case r.binary:
		response.text = binaryNote(r.detail.ResponseType, r.detail.ResponseSize)
	case r.detail.ResponseType == "text/event-stream":
		response.text = withoutStreamComments(response.text)
	case r.detail.ResponseType == "application/json":
		response.text = bytes.TrimLeft(response.text, "\n") // keepalives
	}
	r.detail.RequestTruncated, r.detail.ResponseTruncated = request.truncated, response.truncated
	if r.detail.ModelName == "" {
		r.detail.ModelName = gjson.GetBytes(request.text, "model").String()
	}
	return model.SaveRequestDetail(&r.detail, request.text, response.text)
}

// WaitForRequestDetails waits until the requests that have ended are saved, for
// limit at most.
func WaitForRequestDetails(limit time.Duration) {
	for deadline := time.Now().Add(limit); len(pendingRequestDetails) > 0; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			common.SysError(common.LogText("detailed logs: %d records were not saved before the exit", len(pendingRequestDetails)))
			return
		}
	}
}

// withoutStreamComments removes the comments of an event stream, which are the
// gateway's keepalives.
func withoutStreamComments(stream []byte) []byte {
	kept := make([]byte, 0, len(stream))
	comment := false
	for line := range bytes.Lines(stream) {
		if line[0] == ':' {
			comment = true
			continue
		}
		if !comment || len(bytes.Trim(line, "\r\n")) > 0 {
			kept = append(kept, line...)
		}
		comment = false
	}
	return kept
}
