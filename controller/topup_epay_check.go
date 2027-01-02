package controller

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"

	"github.com/Calcium-Ion/go-epay/epay"
	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/shopspring/decimal"
)

const (
	epayQueryPath    = "/api.php"
	epayRSAQueryPath = "/api/pay/query"
	epayQueryTimeout = 10 * time.Second
	// epayOrderPaid is the only status of an order whose money is there. 0 is
	// unpaid, 2 refunded, 3 frozen and 4 authorized.
	epayOrderPaid = "1"
	// epayReportAge is how old, in seconds, an order can be for a report of its
	// payment to be believed without asking. A report does not expire, and the
	// payment may have been refunded since.
	epayReportAge = 5 * 60
	// epayCheckBatch limits how long one run takes. What is left is due in the
	// next one.
	epayCheckBatch = 50
	// epayCheckMaxFailures ends a run when Epay does not answer at all.
	epayCheckMaxFailures = 3
)

var (
	errEpayOrderUnpaid = errors.New("the order is not paid")
	// errEpayOrderReversed is an order that was paid and has been refunded, in
	// full or in part, or frozen.
	errEpayOrderReversed = fmt.Errorf("%w: it is refunded or frozen", errEpayOrderUnpaid)
	errEpayQueryHTTPS    = errors.New("the Epay endpoint must use https, because a query contains the merchant key")
	// errEpayRefused wraps what Epay answers instead of an order.
	errEpayRefused = errors.New("epay refused the query")
)

// epayTransport always verifies who answers, also when
// TLS_INSECURE_SKIP_VERIFY is set for AI upstreams: an unsigned answer credits
// an order, and the query contains the merchant key. A query of the local
// network, which may be plain http, does not leave it through a proxy.
var epayTransport = &http.Transport{
	Proxy: func(req *http.Request) (*url.URL, error) {
		if isLocalHost(req.URL.Hostname()) {
			return nil, nil
		}
		return http.ProxyFromEnvironment(req)
	},
	TLSClientConfig:     &tls.Config{MinVersion: tls.VersionTLS12},
	TLSHandshakeTimeout: epayQueryTimeout,
	IdleConnTimeout:     30 * time.Second,
}

// epayField reads a string, a number or null: gateways differ in the types they
// send.
type epayField string

func (f *epayField) UnmarshalJSON(data []byte) error {
	if bytes.HasPrefix(data, []byte(`"`)) {
		var text string
		if err := common.Unmarshal(data, &text); err != nil {
			return err
		}
		*f = epayField(strings.TrimSpace(text))
		return nil
	}
	if *f = epayField(data); *f == "null" {
		*f = ""
	}
	return nil
}

type epayOrder struct {
	Code       epayField `json:"code"`
	Msg        epayField `json:"msg"`
	PartnerID  epayField `json:"pid"`
	OutTradeNo epayField `json:"out_trade_no"`
	Type       epayField `json:"type"`
	Money      epayField `json:"money"`
	Status     epayField `json:"status"`
	EndTime    epayField `json:"endtime"`
	// RefundMoney is there when a part was refunded. The status stays 1 then.
	RefundMoney epayField `json:"refundmoney"`
}

// queryEpayOrder asks Epay about an order and returns it when it is paid in
// full. errEpayOrderUnpaid and errEpayRefused are answers; any other error
// means that Epay could not be asked. No error contains the merchant key.
func queryEpayOrder(ctx context.Context, client *epay.Client, tradeNo string, money float64) (*epayOrder, error) {
	isRSA := isEpayRSAClient(client)
	target := *client.BaseUrl
	target.RawPath, target.RawQuery, target.Fragment = "", "", ""
	method, form := http.MethodGet, url.Values{}
	if isRSA {
		signed, err := client.SignParams(map[string]string{"out_trade_no": tradeNo})
		if err != nil {
			return nil, err
		}
		for key, value := range signed {
			form.Set(key, value)
		}
		target.Path = path.Join(target.Path, epayRSAQueryPath)
		method = http.MethodPost
	} else {
		// The protocol takes the key itself, and only in the URL.
		if target.Scheme != "https" && !isLocalHost(target.Hostname()) {
			return nil, errEpayQueryHTTPS
		}
		target.Path = path.Join(target.Path, epayQueryPath)
		target.RawQuery = url.Values{
			"act": {"order"}, "pid": {client.Config.PartnerID}, "key": {client.Config.Key}, "out_trade_no": {tradeNo},
		}.Encode()
	}

	body, err := doEpayQuery(ctx, method, &target, form)
	if err != nil {
		return nil, err
	}
	var order epayOrder
	if err := common.Unmarshal(body, &order); err != nil || order.Code == "" {
		return nil, errors.New("epay did not answer the query with an order")
	}
	success := epayField("1")
	if isRSA {
		success = "0"
	}
	if order.Code != success {
		// An order that Epay does not know is one whose user never got to its
		// payment page.
		if (!isRSA && order.Code == "-1") || (strings.Contains(string(order.Msg), "订单") && strings.Contains(string(order.Msg), "不存在")) {
			return nil, errEpayOrderUnpaid
		}
		return nil, fmt.Errorf("%w: code %s: %s", errEpayRefused, order.Code, common.LocalLogPreview(string(order.Msg)))
	}
	if isRSA {
		if _, err := client.VerifyResponse(body); err != nil {
			return nil, err
		}
	}
	if string(order.OutTradeNo) != tradeNo || (order.PartnerID != "" && string(order.PartnerID) != client.Config.PartnerID) {
		return nil, errors.New("epay answered with another order")
	}
	refunded, _ := decimal.NewFromString(string(order.RefundMoney)) // 0 without one
	if order.Status == "2" || order.Status == "3" || refunded.IsPositive() {
		return nil, errEpayOrderReversed
	}
	if order.Status != epayOrderPaid {
		return nil, errEpayOrderUnpaid
	}
	paid, err := decimal.NewFromString(string(order.Money))
	if err != nil || paid.LessThan(decimal.NewFromFloat(money).Round(2).Sub(decimal.New(1, -2))) {
		return nil, fmt.Errorf("%w: the order is over %.2f, Epay reports %q", errEpayRefused, money, string(order.Money))
	}
	return &order, nil
}

func doEpayQuery(ctx context.Context, method string, target *url.URL, form url.Values) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, epayQueryTimeout)
	defer cancel()
	req := (&http.Request{Method: method, URL: target, Header: http.Header{}}).WithContext(ctx)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; new-api)")
	if method == http.MethodPost {
		encoded := form.Encode()
		req.Body, req.ContentLength = io.NopCloser(strings.NewReader(encoded)), int64(len(encoded))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	// Not through an http.Client: that reads redirects, and names the URL with
	// the merchant key in its errors.
	resp, err := epayTransport.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("epay answered the query with HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, epayRSAMaxResponseBytes))
	if err != nil {
		return nil, err
	}
	return bytes.TrimPrefix(bytes.TrimSpace(body), []byte("\xef\xbb\xbf")), nil
}

// isLocalHost tells whether requests to host stay on this machine or in its
// private network, such as the name of another container.
func isLocalHost(host string) bool {
	if ip := net.ParseIP(host); ip != nil {
		return ip.IsLoopback() || ip.IsPrivate()
	}
	return !strings.Contains(host, ".")
}

// paidAt is when the order was paid by the clock of Epay, which shows China
// Standard Time. A time that cannot be true counts as now.
func (order *epayOrder) paidAt(createdAt int64) int64 {
	const clockDifference = 60
	now := common.GetTimestamp()
	endTime, err := time.ParseInLocation(time.DateTime, string(order.EndTime), time.FixedZone("CST", 8*60*60))
	if err != nil || endTime.Unix() < createdAt-clockDifference || endTime.Unix() > now+clockDifference {
		return now
	}
	return min(endTime.Unix(), now)
}

// epayMethod is the payment method that Epay reports, empty when it is none of
// this site's.
func (order *epayOrder) method() string {
	if operation_setting.ContainsPayMethod(string(order.Type)) {
		return string(order.Type)
	}
	return ""
}

// epayReportTerms are the terms of a top-up order that a signed report says is
// paid. A report can arrive long after the payment, so Epay is asked about an
// order that is not new: when it was paid, which decides its price, and whether
// the payment still stands. The report is believed when Epay cannot be asked.
func epayReportTerms(ctx context.Context, client *epay.Client, tradeNo string) (*model.LatePaymentTerms, error) {
	now := common.GetTimestamp()
	late, err := latePaymentTerms(tradeNo, now)
	if err != nil {
		return nil, err
	}
	topUp, err := model.GetTopUpByTradeNo(tradeNo)
	if errors.Is(err, model.ErrTopUpNotFound) {
		return nil, nil // the settlement reports it
	}
	if err != nil {
		return nil, err
	}
	if topUp.Status != common.TopUpStatusPending || (late == nil && now-topUp.CreateTime < epayReportAge) {
		return late, nil
	}
	order, err := queryEpayOrder(ctx, client, tradeNo, topUp.Money)
	if errors.Is(err, errEpayOrderReversed) {
		return nil, err
	}
	if err != nil {
		common.SysLog(common.LogText("epay order %s is settled by the time of its notification, the time of the payment is unknown: %v", tradeNo, err))
		return late, nil
	}
	return latePaymentTerms(tradeNo, order.paidAt(topUp.CreateTime))
}

// epayCheckHandler asks Epay about unpaid orders and credits those that are
// paid. Epay sends a notification only a few times, so without this a payment
// made while this server could not be reached is never credited.
type epayCheckHandler struct{}

func (epayCheckHandler) Type() string { return model.SystemTaskTypeEpayCheck }

func (epayCheckHandler) Enabled() bool {
	if !operation_setting.GetPaymentSetting().EpayAutoCheck || !isEpayWebhookEnabled() {
		return false
	}
	due, err := model.UnpaidEpayOrders(common.GetTimestamp(), 1)
	return err == nil && len(due) > 0
}

// epayCheckPayload counts the runs in a row before this one in which nothing
// could be checked.
type epayCheckPayload struct {
	Failures int `json:"failures,omitempty"`
}

// NextRun waits longer after every run in which nothing could be checked, up to
// five minutes, so that an Epay which never answers does not fill the task list.
func (epayCheckHandler) NextRun(latest *model.SystemTask, now int64) (any, bool) {
	const interval, maxInterval = 15, 5 * 60
	next := epayCheckPayload{}
	if latest == nil {
		return next, true
	}
	var summary epayCheckSummary
	if latest.Status == model.SystemTaskStatusFailed && (common.UnmarshalJsonStr(latest.Result, &summary) != nil || summary.Failed == summary.Checked) {
		if err := latest.DecodePayload(&next); err != nil {
			next = epayCheckPayload{}
		}
		next.Failures++
	}
	wait := min(int64(interval)<<min(next.Failures, 10), maxInterval)
	return next, now-latest.UpdatedAt >= wait
}

type epayCheckSummary struct {
	Checked  int `json:"checked"`
	Credited int `json:"credited"`
	Unpaid   int `json:"unpaid"`
	Failed   int `json:"failed"`
}

func (epayCheckHandler) Run(ctx context.Context, task *model.SystemTask, runnerID string) {
	summary, err := checkEpayOrders(ctx)
	status := model.SystemTaskStatusSucceeded
	if err != nil {
		status = model.SystemTaskStatusFailed
		common.SysError(common.LogText("epay order check failed: %v", err))
	}
	finishSystemTaskHandler(task, runnerID, status, summary, err)
}

// checkEpayOrders returns the last error of an order that could not be checked
// or credited.
func checkEpayOrders(ctx context.Context) (epayCheckSummary, error) {
	var summary epayCheckSummary
	client := GetEpayClient()
	if client == nil {
		return summary, errors.New("epay is not configured")
	}
	orders, err := model.UnpaidEpayOrders(common.GetTimestamp(), epayCheckBatch)
	if err != nil {
		return summary, err
	}
	var failure error
	failures := 0
	for i := range orders {
		if ctx.Err() != nil || failures >= epayCheckMaxFailures {
			break
		}
		order := &orders[i]
		summary.Checked++
		paid, err := queryEpayOrder(ctx, client, order.TradeNo, order.Money)
		// An order stays due when Epay could not be asked about it, or when it is
		// paid and the database failed.
		finished := errors.Is(err, errEpayOrderUnpaid) || errors.Is(err, errEpayRefused)
		if err == nil {
			var alreadyDone bool
			alreadyDone, err = settlePaidEpayOrder(order, paid)
			finished = err == nil || model.PaymentOrderRefused(err)
			if err != nil {
				err = fmt.Errorf("order %s is paid but could not be credited: %w", order.TradeNo, err)
			} else if !alreadyDone {
				summary.Credited++
				common.SysLog(common.LogText("epay order %s was paid without a notification and is credited now", order.TradeNo))
			}
		}
		if errors.Is(err, errEpayOrderUnpaid) {
			summary.Unpaid++
			err = nil
		}
		if err == nil {
			failures = 0
		} else {
			failures++
			summary.Failed++
			failure = err
		}
		if finished {
			if err := order.SetEpayChecked(common.GetTimestamp()); err != nil {
				failure = err
			}
		}
	}
	return summary, failure
}

// settlePaidEpayOrder does what the notification of the payment would have
// done, unless that arrived in the meantime. The settlement locks the order, so
// the two do not credit it twice.
func settlePaidEpayOrder(order *model.UnpaidEpayOrder, paid *epayOrder) (alreadyDone bool, err error) {
	LockOrder(order.TradeNo)
	defer UnlockOrder(order.TradeNo)
	if order.IsSubscription {
		current, err := model.FindSubscriptionOrder(order.TradeNo)
		if err != nil || current.Status == common.TopUpStatusSuccess {
			return err == nil, err
		}
		return false, model.CompleteSubscriptionOrder(order.TradeNo, common.GetJsonString(paid), model.PaymentProviderEpay, paid.method())
	}
	late, err := latePaymentTerms(order.TradeNo, paid.paidAt(order.CreateTime))
	if err != nil {
		return false, err
	}
	return model.RechargeEpay(order.TradeNo, paid.method(), "", late)
}
