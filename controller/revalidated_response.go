package controller

import (
	"net/http"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/gin-gonic/gin"
)

// etagVersionPublicContent namespaces the public-content ETag; bump it when
// the JSON envelope served by serveRevalidatedJSON changes shape.
const etagVersionPublicContent = "public-content:v1"

type publicContentResponse struct {
	Success bool   `json:"success"`
	Message string `json:"message"`
	Data    string `json:"data"`
}

type publicDataResponse struct {
	Success bool              `json:"success"`
	Message string            `json:"message"`
	Data    common.RawMessage `json:"data"`
}

// serveRevalidatedJSON writes public content as JSON with a weak
// content-derived ETag and answers conditional requests with 304 Not
// Modified. The ETag is a weak validator derived from the content, so it is
// stable across replicas and JSON encodings, and a new one is issued when
// the content changes. Cache-Control: no-cache forces revalidation before
// reuse, so an admin edit takes effect on the next request; Vary:
// Accept-Encoding keeps the gzip and identity encodings apart in shared
// caches. AllowSharedCache replaces the private-response headers that
// middleware.NoSharedCache sets on every /api response.
func serveRevalidatedJSON(c *gin.Context, content string) {
	body, err := common.Marshal(publicContentResponse{
		Success: true,
		Message: "",
		Data:    content,
	})
	if err != nil {
		writeRevalidatedMarshalError(c, err)
		return
	}
	writeRevalidatedBody(c, common.ETagFor(etagVersionPublicContent, content), body)
}

// serveRevalidatedData is serveRevalidatedJSON for a structured payload: the
// weak ETag is derived from the marshalled data under namespace.
func serveRevalidatedData(c *gin.Context, namespace string, data any) {
	payload, err := common.Marshal(data)
	if err != nil {
		writeRevalidatedMarshalError(c, err)
		return
	}
	body, err := common.Marshal(publicDataResponse{
		Success: true,
		Message: "",
		Data:    payload,
	})
	if err != nil {
		writeRevalidatedMarshalError(c, err)
		return
	}
	writeRevalidatedBody(c, common.ETagFor(namespace, string(payload)), body)
}

// writeRevalidatedBody is the one place the revalidated cache policy is
// written, for every public content route.
func writeRevalidatedBody(c *gin.Context, etag string, body []byte) {
	c.Header("ETag", etag)
	middleware.AllowSharedCache(c, "no-cache")

	if common.ETagMatches(c.GetHeader("If-None-Match"), etag) {
		c.Status(http.StatusNotModified)
		return
	}

	c.Data(http.StatusOK, "application/json; charset=utf-8", body)
}

func writeRevalidatedMarshalError(c *gin.Context, err error) {
	c.JSON(http.StatusInternalServerError, gin.H{
		"success": false,
		"message": err.Error(),
	})
}
