package controller

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/setting"
	"github.com/QuantumNous/new-api/setting/operation_setting"

	"github.com/gin-gonic/gin"
	"github.com/shopspring/decimal"
	"github.com/stripe/stripe-go/v81"
	"github.com/stripe/stripe-go/v81/checkout/session"
	"github.com/stripe/stripe-go/v81/price"
	"github.com/stripe/stripe-go/v81/webhook"
)

var stripeAdaptor = &StripeAdaptor{}

// StripePayRequest represents a payment request for Stripe checkout.
type StripePayRequest struct {
	// Amount uses the configured display unit, including raw tokens in TOKENS mode.
	Amount int64 `json:"amount"`
	// PaymentMethod specifies the payment method (e.g., "stripe").
	PaymentMethod string `json:"payment_method"`
	// SuccessURL is the optional custom URL to redirect after successful payment.
	// If empty, defaults to the server's console log page.
	SuccessURL string `json:"success_url,omitempty"`
	// CancelURL is the optional custom URL to redirect when payment is canceled.
	// If empty, defaults to the server's console topup page.
	CancelURL string `json:"cancel_url,omitempty"`
	shownQuote
}

type StripeAdaptor struct {
	currencyMu sync.Mutex
	priceID    string
	currency   stripe.Currency
	retryAfter time.Time
}

type stripeTopUpQuote struct {
	amount      int64
	units       decimal.Decimal
	creditQuota int
	creditUnits float64
	unitPrice   decimal.Decimal
	total       decimal.Decimal
	regular     decimal.Decimal
	promotion   operation_setting.TopUpPromotionSelection
}

func quoteStripeTopUp(userID int, amount int64, group string) (stripeTopUpQuote, error) {
	if minimum := minimumTopUp(setting.StripeMinTopUp); amount < minimum {
		return stripeTopUpQuote{}, common.NewMessage("Top-up amount cannot be less than {{min}}", map[string]any{"min": minimum})
	}
	q, err := unroundedTopUpQuantity(userID, amount)
	if err != nil {
		return stripeTopUpQuote{}, err
	}
	// The limit is expressed in price units even when the request uses tokens.
	const maxUnits = 10000
	if q.units.GreaterThan(decimal.NewFromInt(maxUnits)) {
		maximum := int64(maxUnits)
		if operation_setting.GetQuotaDisplayType() == operation_setting.QuotaDisplayTypeTokens {
			maximum = decimal.NewFromInt(maxUnits).Mul(decimal.NewFromFloat(common.QuotaPerUnit)).Floor().IntPart()
		}
		return stripeTopUpQuote{}, common.NewMessage("Top-up amount cannot exceed {{max}}", map[string]any{"max": maximum})
	}
	unitPrice := setting.StripeUnitPrice
	ratio, total, regular := q.paymentTerms(unitPrice, group)
	total = total.Round(2)
	if total.LessThanOrEqual(decimal.New(1, -2)) {
		return stripeTopUpQuote{}, common.NewMessage("Payment amount is too low")
	}
	// Apply the group ratio before rounding. A discount affects only the charge.
	quota, err := validateCreditedQuota(q.unroundedQuota.Mul(ratio))
	if err != nil {
		return stripeTopUpQuote{}, err
	}
	return stripeTopUpQuote{
		amount:      q.wholeUnits(),
		units:       q.units,
		creditUnits: q.units.Mul(ratio).InexactFloat64(),
		creditQuota: quota,
		unitPrice:   decimal.NewFromFloat(unitPrice),
		total:       total,
		regular:     regular.Round(2),
		promotion:   q.promotion,
	}, nil
}

func checkedStripeQuote(c *gin.Context, id int, amount int64, group string) (stripeTopUpQuote, bool) {
	// Do not sell a new top-up if this deployment would reject its webhook.
	if !isStripeTopUpEnabled() {
		paymentError(c, common.NewMessage("Unsupported payment channel"))
		return stripeTopUpQuote{}, false
	}
	quote, err := quoteStripeTopUp(id, amount, group)
	if err == nil {
		err = model.ValidateTopUpQuotaCapacity(id, quote.creditQuota+quote.promotion.BonusQuota())
	}
	if err != nil {
		paymentError(c, err)
		return stripeTopUpQuote{}, false
	}
	return quote, true
}

// A Price's currency is immutable. Keep only the current ID on this node
// so editing a quantity does not trigger a Stripe call on every keystroke.
// Checkout still verifies the actual subtotal independently of this cache.
func (a *StripeAdaptor) previewCurrency(ctx context.Context) stripe.Currency {
	a.currencyMu.Lock()
	defer a.currencyMu.Unlock()
	id := setting.StripePriceId
	if id == a.priceID && (a.currency != "" || time.Now().Before(a.retryAfter)) {
		return a.currency
	}
	// Share the lookup across previews even if the first one is superseded.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	p, err := stripeTopUpPrice(ctx, id)
	a.priceID = id
	if err != nil || p == nil || p.Currency == "" {
		a.currency = ""
		a.retryAfter = time.Now().Add(10 * time.Second)
		return ""
	}
	a.currency = p.Currency
	return a.currency
}

func (a *StripeAdaptor) RequestAmount(c *gin.Context, req *StripePayRequest) {
	id := c.GetInt("id")
	group, err := model.GetUserGroup(id, true)
	if err != nil {
		paymentError(c, common.NewMessage("Failed to get the user group"))
		return
	}
	quote, ok := checkedStripeQuote(c, id, req.Amount, group)
	if !ok {
		return
	}
	direct := quote.usesConfiguredPrice()
	if !direct || !quote.total.IsInteger() {
		currency := a.previewCurrency(c.Request.Context())
		// A direct Price ID works with a Checkout-only restricted key.
		// An adjusted line item already requires read access to the Price.
		if currency == "" && !direct {
			paymentError(c, common.NewMessage("Failed to start payment"))
			return
		}
		if currency != "" {
			if _, err := stripeMinorAmount(quote.total, currency); err != nil {
				paymentError(c, common.NewMessage("Invalid top-up amount"))
				return
			}
		}
	}
	writeTopUpQuote(c, quote.total.StringFixed(2), quote.promotion, quote.regular.StringFixed(2))
}

func (*StripeAdaptor) RequestPay(c *gin.Context, req *StripePayRequest) {
	if req.PaymentMethod != model.PaymentMethodStripe {
		paymentError(c, common.NewMessage("Unsupported payment channel"))
		return
	}
	if req.SuccessURL != "" && common.ValidateRedirectURL(req.SuccessURL) != nil {
		common.ApiErrorStatus(c, http.StatusBadRequest, common.NewMessage("Payment success redirect URL is not in the trusted domain list"), gin.H{"data": ""})
		return
	}

	if req.CancelURL != "" && common.ValidateRedirectURL(req.CancelURL) != nil {
		common.ApiErrorStatus(c, http.StatusBadRequest, common.NewMessage("Payment cancel redirect URL is not in the trusted domain list"), gin.H{"data": ""})
		return
	}

	id := c.GetInt("id")
	user, err := model.GetUserById(id, false)
	if err != nil || user == nil {
		paymentError(c, common.NewMessage("User does not exist"))
		return
	}
	quote, ok := checkedStripeQuote(c, id, req.Amount, user.Group)
	if !ok || req.refuseChangedQuote(c, quote.total.InexactFloat64(), quote.promotion) {
		return
	}

	checkout, err := createStripeTopUpSession(c.Request.Context(), user.StripeCustomer, user.Email, quote, req.SuccessURL, req.CancelURL)
	if err != nil {
		logger.LogError(c.Request.Context(), common.LogText("Stripe failed to create Checkout Session user_id=%d amount=%d error=%q", id, req.Amount, err.Error()))
		paymentError(c, common.NewMessage("Failed to start payment"))
		return
	}

	referenceId := stripeTradeNo(checkout.ID)
	chargedMoney := quote.total.InexactFloat64()
	topUp := &model.TopUp{
		UserId:          id,
		Amount:          quote.amount,
		CreditQuota:     &quote.creditQuota,
		Money:           quote.creditUnits,
		CheckoutMoney:   &chargedMoney,
		TradeNo:         referenceId,
		PaymentMethod:   model.PaymentMethodStripe,
		PaymentProvider: model.PaymentProviderStripe,
		CreateTime:      time.Now().Unix(),
		Status:          common.TopUpStatusPending,
	}
	if topUp.Amount == 0 {
		topUp.FractionalUnits = new(quote.units.InexactFloat64())
	}
	topUp.SetPromotion(quote.promotion.Applied)
	err = topUp.Insert()
	if err != nil {
		logger.LogError(c.Request.Context(), common.LogText("Stripe failed to create top-up order user_id=%d trade_no=%s amount=%d error=%q", id, referenceId, req.Amount, err.Error()))
		paymentError(c, common.NewMessage("Failed to create order"))
		return
	}
	logger.LogInfo(c.Request.Context(), common.LogText("Stripe top-up order created user_id=%d trade_no=%s amount=%d money=%.2f", id, referenceId, req.Amount, chargedMoney))
	c.JSON(http.StatusOK, gin.H{
		"message": "success",
		"data": gin.H{
			"pay_link": checkout.URL,
		},
	})
}

func RequestStripeAmount(c *gin.Context) {
	var req StripePayRequest
	err := c.ShouldBindJSON(&req)
	if err != nil {
		paymentError(c, common.NewMessage("Invalid parameters"))
		return
	}
	stripeAdaptor.RequestAmount(c, &req)
}

func RequestStripePay(c *gin.Context) {
	var req StripePayRequest
	err := c.ShouldBindJSON(&req)
	if err != nil {
		paymentError(c, common.NewMessage("Invalid parameters"))
		return
	}
	stripeAdaptor.RequestPay(c, &req)
}

func StripeWebhook(c *gin.Context) {
	ctx := c.Request.Context()
	if !isStripeWebhookEnabled() {
		logger.LogWarn(ctx, common.LogText("Stripe webhook rejected reason=webhook_disabled path=%q client_ip=%s", c.Request.RequestURI, c.ClientIP()))
		c.AbortWithStatus(http.StatusForbidden)
		return
	}

	payload, err := io.ReadAll(c.Request.Body)
	if err != nil {
		logger.LogError(ctx, common.LogText("Stripe webhook failed to read request body path=%q client_ip=%s error=%q", c.Request.RequestURI, c.ClientIP(), err.Error()))
		c.AbortWithStatus(http.StatusServiceUnavailable)
		return
	}

	signature := c.GetHeader("Stripe-Signature")
	event, err := webhook.ConstructEventWithOptions(payload, signature, setting.StripeWebhookSecret, webhook.ConstructEventOptions{
		IgnoreAPIVersionMismatch: true,
	})

	if err != nil {
		logger.LogWarn(ctx, common.LogText("Stripe webhook signature verification failed path=%q client_ip=%s error=%q", c.Request.RequestURI, c.ClientIP(), err.Error()))
		c.AbortWithStatus(http.StatusBadRequest)
		return
	}

	callerIp := c.ClientIP()
	logger.LogInfo(ctx, common.LogText("Stripe webhook signature verified event_type=%s client_ip=%s path=%q", string(event.Type), callerIp, c.Request.RequestURI))
	if event.Data == nil {
		c.AbortWithStatus(http.StatusBadRequest)
		return
	}
	switch event.Type {
	case stripe.EventTypeCheckoutSessionCompleted, stripe.EventTypeCheckoutSessionExpired,
		stripe.EventTypeCheckoutSessionAsyncPaymentSucceeded, stripe.EventTypeCheckoutSessionAsyncPaymentFailed:
		sessionID, _ := event.Data.Object["id"].(string)
		reference, _ := event.Data.Object["client_reference_id"].(string)
		created, _ := event.Data.Object["created"].(float64)
		var tradeNo string
		tradeNo, err = stripeSessionTradeNo(ctx, sessionID, reference, int64(created), event.Data.Object["payment_link"] != nil)
		if err != nil {
			logger.LogError(ctx, common.LogText("Stripe order lookup failed, waiting for the event again session=%s client_reference_id=%q event_type=%s client_ip=%s error=%q", sessionID, reference, string(event.Type), callerIp, err.Error()))
			break
		}
		switch event.Type {
		case stripe.EventTypeCheckoutSessionCompleted:
			err = sessionCompleted(ctx, event, tradeNo, callerIp)
		case stripe.EventTypeCheckoutSessionExpired:
			err = sessionExpired(ctx, event, tradeNo)
		case stripe.EventTypeCheckoutSessionAsyncPaymentSucceeded:
			err = sessionAsyncPaymentSucceeded(ctx, event, tradeNo, callerIp)
		case stripe.EventTypeCheckoutSessionAsyncPaymentFailed:
			err = sessionAsyncPaymentFailed(ctx, tradeNo, callerIp)
		}
	case stripe.EventTypeInvoicePaid, stripe.EventTypeInvoicePaymentSucceeded:
		err = invoicePaid(ctx, event, callerIp)
	default:
		logger.LogInfo(ctx, common.LogText("Stripe webhook ignored event event_type=%s client_ip=%s", string(event.Type), callerIp))
	}
	c.Status(paymentCallbackStatus(err))
}

// paymentCallbackStatus answers a gateway's callback that ended with err. A
// gateway sends a callback again until it gets a 2xx, and gives up on an
// address that never answers one: only an order that this server could not
// process this time gets a 503, not one that would be refused again.
func paymentCallbackStatus(err error) int {
	if err == nil || model.PaymentOrderRefused(err) {
		return http.StatusOK
	}
	return http.StatusServiceUnavailable
}

func sessionCompleted(ctx context.Context, event stripe.Event, referenceId, callerIp string) error {
	customerId := event.GetObjectValue("customer")
	status := event.GetObjectValue("status")
	if "complete" != status {
		logger.LogWarn(ctx, common.LogText("Stripe checkout.completed has unexpected status, ignored trade_no=%s status=%s client_ip=%s", referenceId, status, callerIp))
		return nil
	}

	paymentStatus := event.GetObjectValue("payment_status")
	if paymentStatus != "paid" {
		logger.LogInfo(ctx, common.LogText("Stripe Checkout payment not completed, waiting for async result trade_no=%s payment_status=%s client_ip=%s", referenceId, paymentStatus, callerIp))
		late, err := latePaymentTerms(referenceId, event.Created)
		if err != nil {
			return err
		}
		return model.RecordTopUpConfirmed(referenceId, event.Created, late)
	}

	return fulfillOrder(ctx, event, referenceId, customerId, callerIp)
}

// sessionAsyncPaymentSucceeded handles delayed payment methods (bank transfer, SEPA, etc.)
// that confirm payment after the checkout session completes.
func sessionAsyncPaymentSucceeded(ctx context.Context, event stripe.Event, referenceId, callerIp string) error {
	customerId := event.GetObjectValue("customer")
	logger.LogInfo(ctx, common.LogText("Stripe async payment succeeded trade_no=%s client_ip=%s", referenceId, callerIp))

	return fulfillOrder(ctx, event, referenceId, customerId, callerIp)
}

// sessionAsyncPaymentFailed marks orders as failed when delayed payment methods
// ultimately fail (e.g. bank transfer not received, SEPA rejected).
func sessionAsyncPaymentFailed(ctx context.Context, referenceId, callerIp string) error {
	logger.LogWarn(ctx, common.LogText("Stripe async payment failed trade_no=%s client_ip=%s", referenceId, callerIp))

	if len(referenceId) == 0 {
		logger.LogWarn(ctx, common.LogText("Stripe async payment failed event missing order number client_ip=%s", callerIp))
		return nil
	}

	return closeStripeOrder(ctx, referenceId, common.TopUpStatusFailed)
}

// closeStripeOrder ends an unpaid order: a top-up with status, a subscription
// order as expired, the only end it has without a payment. An order that is no
// longer pending keeps its status.
func closeStripeOrder(ctx context.Context, referenceId string, status string) error {
	LockOrder(referenceId)
	defer UnlockOrder(referenceId)

	err := model.ExpireSubscriptionOrder(referenceId, model.PaymentProviderStripe)
	if errors.Is(err, model.ErrSubscriptionOrderNotFound) {
		err = model.UpdatePendingTopUpStatus(referenceId, model.PaymentProviderStripe, status)
	}
	switch {
	case err == nil:
		logger.LogInfo(ctx, common.LogText("Stripe order closed without payment trade_no=%s status=%s", referenceId, status))
	case model.PaymentOrderRefused(err):
		logger.LogWarn(ctx, common.LogText("Stripe order not closed trade_no=%s status=%s reason=%q", referenceId, status, err.Error()))
	default:
		logger.LogError(ctx, common.LogText("Stripe order not closed, waiting for the callback again trade_no=%s status=%s error=%q", referenceId, status, err.Error()))
	}
	return err
}

// fulfillOrder is the shared logic for crediting quota after payment is confirmed.
func fulfillOrder(ctx context.Context, event stripe.Event, referenceId string, customerId string, callerIp string) error {
	if len(referenceId) == 0 {
		logger.LogWarn(ctx, common.LogText("Stripe order completion missing order number client_ip=%s", callerIp))
		return nil
	}

	LockOrder(referenceId)
	defer UnlockOrder(referenceId)
	payload := map[string]any{
		"customer":     customerId,
		"amount_total": event.GetObjectValue("amount_total"),
		"currency":     strings.ToUpper(event.GetObjectValue("currency")),
		"event_type":   string(event.Type),
	}
	err := model.CompleteSubscriptionOrder(referenceId, common.GetJsonString(payload), model.PaymentProviderStripe, "")
	if err == nil {
		logger.LogInfo(ctx, common.LogText("Stripe subscription order processed trade_no=%s event_type=%s client_ip=%s", referenceId, string(event.Type), callerIp))
		return nil
	}
	if !errors.Is(err, model.ErrSubscriptionOrderNotFound) {
		logger.LogError(ctx, common.LogText("Stripe subscription order processing failed trade_no=%s event_type=%s client_ip=%s error=%q", referenceId, string(event.Type), callerIp, err.Error()))
		return err
	}

	paidAt := event.Created
	if event.Type == stripe.EventTypeCheckoutSessionAsyncPaymentSucceeded {
		// A bank debit arrives days after the buyer agreed to it. If the order
		// bought less already then, that time was recorded (sessionCompleted).
		paidAt = 0
	}
	late, err := latePaymentTerms(referenceId, paidAt)
	if err == nil {
		err = model.Recharge(referenceId, customerId, callerIp, late)
	}
	if err != nil {
		logger.LogError(ctx, common.LogText("Stripe top-up processing failed trade_no=%s event_type=%s client_ip=%s error=%q", referenceId, string(event.Type), callerIp, err.Error()))
		return err
	}

	total, _ := strconv.ParseFloat(event.GetObjectValue("amount_total"), 64)
	currency := strings.ToUpper(event.GetObjectValue("currency"))
	logger.LogInfo(ctx, common.LogText("Stripe top-up succeeded trade_no=%s amount_total=%.2f currency=%s event_type=%s client_ip=%s", referenceId, total/100, currency, string(event.Type), callerIp))
	return nil
}

// invoicePaid credits the invoice with which Stripe charged a plan for another
// period. The first period is credited by the checkout, and Stripe reports
// every other invoice of the account here too. An endpoint may subscribe to
// both events of a paid invoice.
func invoicePaid(ctx context.Context, event stripe.Event, callerIp string) error {
	// The API version of the endpoint decides where the subscription and the price
	// of a line are: they moved with 2025-03-31.
	var invoice struct {
		ID            string                      `json:"id"`
		BillingReason stripe.InvoiceBillingReason `json:"billing_reason"`
		Customer      string                      `json:"customer"`
		AmountPaid    int64                       `json:"amount_paid"`
		Currency      string                      `json:"currency"`
		Subscription  string                      `json:"subscription"`
		Parent        struct {
			SubscriptionDetails struct {
				Subscription string `json:"subscription"`
			} `json:"subscription_details"`
		} `json:"parent"`
		Lines struct {
			Data []struct {
				Type      string `json:"type"`
				Proration bool   `json:"proration"`
				Period    struct {
					End int64 `json:"end"`
				} `json:"period"`
				Price struct {
					ID string `json:"id"`
				} `json:"price"`
				Parent struct {
					Type                    string `json:"type"`
					SubscriptionItemDetails struct {
						Proration bool `json:"proration"`
					} `json:"subscription_item_details"`
				} `json:"parent"`
				Pricing struct {
					PriceDetails struct {
						Price string `json:"price"`
					} `json:"price_details"`
				} `json:"pricing"`
			} `json:"data"`
		} `json:"lines"`
	}
	if err := common.Unmarshal(event.Data.Raw, &invoice); err != nil {
		logger.LogError(ctx, common.LogText("Stripe invoice cannot be read event_type=%s client_ip=%s error=%q", string(event.Type), callerIp, err.Error()))
		return err
	}
	if invoice.BillingReason != stripe.InvoiceBillingReasonSubscriptionCycle {
		logger.LogInfo(ctx, common.LogText("Stripe invoice is no renewal, ignored invoice=%s billing_reason=%s client_ip=%s", invoice.ID, string(invoice.BillingReason), callerIp))
		return nil
	}
	subscriptionId := cmp.Or(invoice.Subscription, invoice.Parent.SubscriptionDetails.Subscription)
	if invoice.ID == "" || subscriptionId == "" {
		// Asked for no subscription, Stripe would list the sessions of all buyers.
		logger.LogError(ctx, common.LogText("Stripe renewal names no invoice or subscription, ignored invoice=%s subscription=%s client_ip=%s", invoice.ID, subscriptionId, callerIp))
		return nil
	}

	LockOrder(invoice.ID)
	defer UnlockOrder(invoice.ID)

	// Our orders do not store the subscription they started, but the number of
	// the order comes from its Checkout Session.
	client := session.Client{B: stripe.GetBackend(stripe.APIBackend), Key: setting.StripeApiSecret}
	sessions := client.List(&stripe.CheckoutSessionListParams{
		ListParams:   stripe.ListParams{Context: ctx},
		Subscription: stripe.String(subscriptionId),
	})
	referenceId := ""
	if sessions.Next() {
		checkout := sessions.CheckoutSession()
		var err error
		referenceId, err = stripeSessionTradeNo(ctx, checkout.ID, checkout.ClientReferenceID, checkout.Created, checkout.PaymentLink != nil)
		if err != nil {
			logger.LogError(ctx, common.LogText("Stripe renewal processing failed invoice=%s subscription=%s first_trade_no=%s client_ip=%s error=%q", invoice.ID, subscriptionId, checkout.ClientReferenceID, callerIp, err.Error()))
			return err
		}
	}
	if err := sessions.Err(); err != nil {
		logger.LogError(ctx, common.LogText("Stripe did not answer whose renewal it is, waiting for the event again invoice=%s subscription=%s client_ip=%s error=%q", invoice.ID, subscriptionId, callerIp, err.Error()))
		return err
	}
	order, err := model.FindSubscriptionOrder(referenceId)
	if err != nil && !errors.Is(err, model.ErrSubscriptionOrderNotFound) {
		logger.LogError(ctx, common.LogText("Stripe renewal processing failed invoice=%s subscription=%s first_trade_no=%s client_ip=%s error=%q", invoice.ID, subscriptionId, referenceId, callerIp, err.Error()))
		return err
	}
	// Old orders may have an empty payment_provider, so payment_method counts then.
	if err != nil || cmp.Or(order.PaymentProvider, order.PaymentMethod) != model.PaymentProviderStripe {
		logger.LogWarn(ctx, common.LogText("Stripe renewal is not of a plan sold here, ignored invoice=%s subscription=%s first_trade_no=%s client_ip=%s", invoice.ID, subscriptionId, referenceId, callerIp))
		return nil
	}

	// The line of the subscription itself names the period and the price that were
	// charged. An invoice can also bill one-time items and, as prorations, what an
	// earlier change of the subscription still costs.
	charged := model.StripeRenewal{InvoiceId: invoice.ID, PlanId: order.PlanId, Money: order.Money}
	priceId := ""
	for _, line := range invoice.Lines.Data {
		if line.Type != "subscription" && line.Parent.Type != "subscription_item_details" || line.Proration || line.Parent.SubscriptionItemDetails.Proration {
			continue
		}
		charged.PeriodEnd, priceId = line.Period.End, cmp.Or(line.Price.ID, line.Pricing.PriceDetails.Price)
		break
	}
	// The subscription can be moved to another price at Stripe. A price that no
	// plan has is mostly an old one of the same plan, which subscribers keep
	// after its owner has raised the price.
	plan, err := model.FindStripePricePlan(priceId, order.PlanId)
	if err != nil {
		logger.LogError(ctx, common.LogText("Stripe renewal processing failed invoice=%s subscription=%s first_trade_no=%s client_ip=%s error=%q", invoice.ID, subscriptionId, referenceId, callerIp, err.Error()))
		return err
	}
	if plan != nil && plan.Id != order.PlanId {
		charged.PlanId, charged.Money = plan.Id, plan.PriceAmount
	} else if plan == nil && priceId != "" {
		planPriceId := ""
		if bought, err := model.GetSubscriptionPlanById(order.PlanId); err == nil {
			planPriceId = bought.StripePriceId
		}
		logger.LogWarn(ctx, common.LogText("Stripe renewal has a price that no plan has, the plan first bought is renewed invoice=%s subscription=%s price=%s plan_id=%d plan_price=%s client_ip=%s", invoice.ID, subscriptionId, priceId, order.PlanId, planPriceId, callerIp))
	}
	// Orders are in USD. What another currency is worth in it is not known here,
	// so the price of the plan stands for it.
	if strings.EqualFold(invoice.Currency, string(stripe.CurrencyUSD)) {
		charged.Money = decimal.New(invoice.AmountPaid, -2).InexactFloat64()
	}

	charged.ProviderPayload = common.GetJsonString(map[string]any{
		"customer":       invoice.Customer,
		"amount_paid":    invoice.AmountPaid,
		"currency":       strings.ToUpper(invoice.Currency),
		"event_type":     string(event.Type),
		"subscription":   subscriptionId,
		"first_trade_no": referenceId,
	})
	if err := model.RenewStripeSubscription(order, charged); err != nil {
		logger.LogError(ctx, common.LogText("Stripe renewal processing failed invoice=%s subscription=%s first_trade_no=%s client_ip=%s error=%q", invoice.ID, subscriptionId, referenceId, callerIp, err.Error()))
		return err
	}
	logger.LogInfo(ctx, common.LogText("Stripe renewal processed invoice=%s subscription=%s first_trade_no=%s event_type=%s client_ip=%s", invoice.ID, subscriptionId, referenceId, string(event.Type), callerIp))
	return nil
}

func sessionExpired(ctx context.Context, event stripe.Event, referenceId string) error {
	status := event.GetObjectValue("status")
	if "expired" != status {
		logger.LogWarn(ctx, common.LogText("Stripe checkout.expired has unexpected status, ignored trade_no=%s status=%s", referenceId, status))
		return nil
	}

	if len(referenceId) == 0 {
		logger.LogWarn(ctx, common.LogText("Stripe checkout.expired missing order number"))
		return nil
	}

	return closeStripeOrder(ctx, referenceId, common.TopUpStatusExpired)
}

// The order key binds one local order to one server-created Checkout Session
// without exposing the session ID in wallet history.
func stripeTradeNo(sessionID string) string {
	if sessionID == "" {
		return ""
	}
	return fmt.Sprintf("stripe_%x", common.Sha256Raw([]byte(sessionID))[:16])
}

// stripeSessionTradeNo returns the number of the order that a Checkout Session
// pays. A Stripe signature does not make a payer-supplied client_reference_id
// authoritative: a payer can put any order number on a Payment Link. But before
// v1.0.0 it was all that tied a session to its order, and such orders still get
// payments: for a day those that were open during the update, and renewals for
// as long as the subscription runs. It counts for them only when no link made
// the session and both are of the same age, as this server stored an order
// right after it had created the session. The clock of this server may differ
// from Stripe's by as much as the signature of a webhook allows.
func stripeSessionTradeNo(ctx context.Context, sessionID, reference string, created int64, viaPaymentLink bool) (string, error) {
	var ordered int64
	var err error
	switch {
	case strings.HasPrefix(reference, "sub_ref_"):
		var order *model.SubscriptionOrder
		if order, err = model.FindSubscriptionOrder(reference); err == nil {
			ordered = order.CreateTime
		}
	case strings.HasPrefix(reference, "ref_"):
		var order *model.TopUp
		if order, err = model.GetTopUpByTradeNo(reference); err == nil {
			ordered = order.CreateTime
		}
	default:
		return stripeTradeNo(sessionID), nil
	}
	if err != nil && !model.PaymentOrderRefused(err) {
		return "", err
	}
	const tolerance = int64(webhook.DefaultTolerance / time.Second)
	if !viaPaymentLink && ordered > 0 && created >= ordered-tolerance && created <= ordered+tolerance {
		return reference, nil
	}
	logger.LogWarn(ctx, common.LogText("Stripe session was not made for the order it names, the order stays as it is session=%s client_reference_id=%q payment_link=%t", sessionID, reference, viaPaymentLink))
	return stripeTradeNo(sessionID), nil
}

// A Stripe Price may specify fractional minor units. Only a charge must
// be integral. See https://docs.stripe.com/currencies.
func stripeMinorUnits(amount decimal.Decimal, currency stripe.Currency) decimal.Decimal {
	switch currency {
	case "bhd", "jod", "kwd", "omr", "tnd":
		// Stripe UAE supports these currencies in thousandths. The quote
		// is rounded to two decimals so the last digit is always zero.
		return amount.Shift(3)
	case "bif", "clp", "djf", "gnf", "jpy", "kmf", "krw", "mga", "pyg", "rwf", "vnd", "vuv", "xaf", "xof", "xpf":
		return amount
	default:
		return amount.Shift(2)
	}
}

func stripeMinorAmount(amount decimal.Decimal, currency stripe.Currency) (int64, error) {
	if currency == "" {
		return 0, errors.New("missing Stripe currency")
	}
	// ISK and UGX require two trailing zeroes even for whole-unit charges.
	if (currency == "isk" || currency == "ugx") && !amount.IsInteger() {
		return 0, errors.New("Stripe currency requires whole units")
	}
	amount = stripeMinorUnits(amount, currency)
	if !amount.IsPositive() || !amount.IsInteger() || amount.GreaterThan(decimal.NewFromInt(math.MaxInt64)) {
		return 0, errors.New("amount cannot be represented in Stripe currency")
	}
	return amount.IntPart(), nil
}

func stripeTopUpPrice(ctx context.Context, id string) (*stripe.Price, error) {
	key := setting.StripeApiSecret
	if id == "" || (!strings.HasPrefix(key, "sk_") && !strings.HasPrefix(key, "rk_")) {
		return nil, errors.New("invalid Stripe price configuration")
	}
	client := price.Client{B: stripe.GetBackend(stripe.APIBackend), Key: key}
	params := &stripe.PriceParams{}
	params.Context = ctx
	return client.Get(id, params)
}

func (q stripeTopUpQuote) usesConfiguredPrice() bool {
	return q.amount > 0 && q.unitPrice.Mul(decimal.NewFromInt(q.amount)).Equal(q.total)
}

func (q stripeTopUpQuote) lineItem(ctx context.Context) (*stripe.CheckoutSessionLineItemParams, error) {
	priceID := setting.StripePriceId
	// Ordinary whole-unit purchases keep using the configured Price directly.
	if q.usesConfiguredPrice() {
		return &stripe.CheckoutSessionLineItemParams{Price: stripe.String(priceID), Quantity: stripe.Int64(q.amount)}, nil
	}
	// Use the adjusted total without changing the number of units purchased.
	// Keep the configured product, currency and tax behavior for the inline price.
	p, err := stripeTopUpPrice(ctx, priceID)
	if err != nil {
		return nil, err
	}
	if !p.Active || p.Type != stripe.PriceTypeOneTime || p.BillingScheme != stripe.PriceBillingSchemePerUnit ||
		p.CustomUnitAmount != nil || p.TransformQuantity != nil || p.Product == nil || p.Product.ID == "" {
		return nil, errors.New("Stripe top-up requires an active one-time per-unit price")
	}
	unit := decimal.NewFromInt(p.UnitAmount)
	if p.UnitAmountDecimal > 0 && !math.IsInf(p.UnitAmountDecimal, 0) {
		unit = decimal.NewFromFloat(p.UnitAmountDecimal)
	}
	if !stripeMinorUnits(q.unitPrice, p.Currency).Equal(unit) {
		return nil, errors.New("Stripe price differs from the configured top-up unit price")
	}
	total, err := stripeMinorAmount(q.total, p.Currency)
	if err != nil {
		return nil, err
	}
	data := &stripe.CheckoutSessionLineItemPriceDataParams{
		Currency:   stripe.String(string(p.Currency)),
		Product:    stripe.String(p.Product.ID),
		UnitAmount: stripe.Int64(total),
	}
	if p.TaxBehavior == stripe.PriceTaxBehaviorExclusive || p.TaxBehavior == stripe.PriceTaxBehaviorInclusive {
		data.TaxBehavior = stripe.String(string(p.TaxBehavior))
	}
	return &stripe.CheckoutSessionLineItemParams{PriceData: data, Quantity: stripe.Int64(1)}, nil
}

func createStripeTopUpSession(ctx context.Context, customerId, email string, quote stripeTopUpQuote, successURL, cancelURL string) (*stripe.CheckoutSession, error) {
	if !strings.HasPrefix(setting.StripeApiSecret, "sk_") && !strings.HasPrefix(setting.StripeApiSecret, "rk_") {
		return nil, errors.New("invalid Stripe API key")
	}
	item, err := quote.lineItem(ctx)
	if err != nil {
		return nil, err
	}

	// Use custom URLs if provided, otherwise use defaults
	if successURL == "" {
		successURL = paymentReturnPath("/usage-logs")
	}
	if cancelURL == "" {
		cancelURL = paymentReturnPath("/wallet")
	}

	params := &stripe.CheckoutSessionParams{
		SuccessURL:          stripe.String(successURL),
		CancelURL:           stripe.String(cancelURL),
		LineItems:           []*stripe.CheckoutSessionLineItemParams{item},
		Mode:                stripe.String(string(stripe.CheckoutSessionModePayment)),
		AllowPromotionCodes: stripe.Bool(setting.StripePromotionCodesEnabled),
	}

	params.Context = ctx
	checkout, err := createStripeCheckoutSession(params, customerId, email)
	if err != nil {
		return nil, err
	}
	// Compare before customer-entered promotion codes and taxes.
	expected, err := stripeMinorAmount(quote.total, checkout.Currency)
	if err != nil || checkout.AmountSubtotal != expected {
		if checkout.Status == stripe.CheckoutSessionStatusOpen {
			client := session.Client{B: stripe.GetBackend(stripe.APIBackend), Key: setting.StripeApiSecret}
			expire := &stripe.CheckoutSessionExpireParams{}
			expire.Context = ctx
			if _, expireErr := client.Expire(checkout.ID, expire); expireErr != nil {
				return nil, fmt.Errorf("failed to expire Stripe Checkout with mismatched subtotal: %w", expireErr)
			}
		}
		return nil, errors.New("Stripe Checkout subtotal differs from the top-up quote")
	}
	return checkout, nil
}

func createStripeCheckoutSession(params *stripe.CheckoutSessionParams, customerId, email string) (*stripe.CheckoutSession, error) {
	if customerId == "" {
		if email != "" {
			params.CustomerEmail = stripe.String(email)
		}

		// For a subscription Stripe creates one anyway, and refuses the parameter.
		if *params.Mode != string(stripe.CheckoutSessionModeSubscription) {
			params.CustomerCreation = stripe.String(string(stripe.CheckoutSessionCustomerCreationAlways))
		}
	} else {
		params.Customer = stripe.String(customerId)
	}

	client := session.Client{B: stripe.GetBackend(stripe.APIBackend), Key: setting.StripeApiSecret}
	checkout, err := client.New(params)
	if err != nil {
		return nil, err
	}
	if checkout.ID == "" || checkout.URL == "" {
		return nil, errors.New("Stripe returned an incomplete Checkout Session")
	}
	return checkout, nil
}
