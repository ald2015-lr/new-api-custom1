package service

import (
	"context"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/gin-gonic/gin"
)

// billingWork is something that has to end before the process does, because a
// charge depends on it: a running request, which is charged when it ends, its
// settlement, or the refund of a failed request, which runs after the answer.
type billingWork struct {
	// client is the connection of a running request.
	client net.Conn
	// open describes what stays open when the process exits now, "" for
	// nothing.
	open func() string
}

var openBillingWork = struct {
	sync.Mutex
	work map[*billingWork]struct{}
	none chan struct{} // closed when work becomes empty; nil while nobody waits
}{work: map[*billingWork]struct{}{}}

// startBillingWork makes WaitForBilling wait until ended is called.
func startBillingWork(work *billingWork) (ended func()) {
	openBillingWork.Lock()
	defer openBillingWork.Unlock()
	openBillingWork.work[work] = struct{}{}
	return func() {
		openBillingWork.Lock()
		defer openBillingWork.Unlock()
		delete(openBillingWork.work, work)
		if len(openBillingWork.work) == 0 && openBillingWork.none != nil {
			close(openBillingWork.none)
			openBillingWork.none = nil
		}
	}
}

type clientConnKey struct{}

// KeepClientConn is the ConnContext of the server: it lets DrainServer end the
// connection of a running request.
func KeepClientConn(ctx context.Context, conn net.Conn) context.Context {
	return context.WithValue(ctx, clientConnKey{}, conn)
}

// TrackRequest makes the server wait for the request at its exit, until ended
// is called.
func TrackRequest(c *gin.Context) (ended func()) {
	client, _ := c.Request.Context().Value(clientConnKey{}).(net.Conn)
	return startBillingWork(&billingWork{client: client, open: func() string {
		session, ok := common.GetContextKeyType[*BillingSession](c, constant.ContextKeyBillingSession)
		if !ok {
			return ""
		}
		return session.openCharge()
	}})
}

// DrainServer takes no new requests and gives the running ones until timeout.
// What runs after that ends like the request of a client that left, which
// charges what it has delivered. http.Server does not wait for WebSocket
// sessions; they end this way as soon as no other request runs.
func DrainServer(srv *http.Server, timeout time.Duration) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	if err := srv.Shutdown(ctx); err != nil {
		common.SysError(common.LogText("server forced to shutdown: %v", err))
		_ = srv.Close()
	}
	openBillingWork.Lock()
	defer openBillingWork.Unlock()
	for work := range openBillingWork.work {
		if work.client != nil {
			_ = work.client.Close()
		}
	}
}

// WaitForBilling returns when every request has ended and every refund is made.
// It waits for limit at most, logs what is open then and returns an error.
func WaitForBilling(limit time.Duration) error {
	openBillingWork.Lock()
	if len(openBillingWork.work) == 0 {
		openBillingWork.Unlock()
		return nil
	}
	none := make(chan struct{})
	openBillingWork.none = none
	openBillingWork.Unlock()
	select {
	case <-none:
		return nil
	case <-time.After(limit):
	}
	openBillingWork.Lock()
	defer openBillingWork.Unlock()
	for work := range openBillingWork.work {
		if open := work.open(); open != "" {
			common.SysError(common.LogText("usage at exit: it is not known whether it was written, please check: %s", open))
		}
	}
	return context.DeadlineExceeded
}
