package controller

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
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
	"github.com/stripe/stripe-go/v81/webhook"
	"github.com/thanhpk/randstr"
)

var stripeAdaptor = &StripeAdaptor{}

// StripePayRequest represents a payment request for Stripe checkout.
type StripePayRequest struct {
	// Amount is the quantity of units to purchase.
	Amount int64 `json:"amount"`
	// PaymentMethod specifies the payment method (e.g., "stripe").
	PaymentMethod string `json:"payment_method"`
	// SuccessURL is the optional custom URL to redirect after successful payment.
	// If empty, defaults to the server's console log page.
	SuccessURL string `json:"success_url,omitempty"`
	// CancelURL is the optional custom URL to redirect when payment is canceled.
	// If empty, defaults to the server's console topup page.
	CancelURL string `json:"cancel_url,omitempty"`
}

type StripeAdaptor struct {
}

func (*StripeAdaptor) RequestAmount(c *gin.Context, req *StripePayRequest) {
	if req.Amount < getStripeMinTopup() {
		paymentError(c, common.NewMessage("Top-up amount cannot be less than {{min}}", map[string]any{"min": getStripeMinTopup()}))
		return
	}
	if req.Amount > 10000 {
		paymentError(c, common.NewMessage("Top-up amount cannot exceed {{max}}", map[string]any{"max": 10000}))
		return
	}
	id := c.GetInt("id")
	group, err := model.GetUserGroup(id, true)
	if err != nil {
		paymentError(c, common.NewMessage("Failed to get the user group"))
		return
	}
	promotion, err := resolveTopUpPromotion(id, req.Amount, model.PaymentProviderStripe, common.GetTimestamp())
	if err != nil {
		paymentError(c, err)
		return
	}
	if rejectInvalidCreditedQuota(c, id, getStripeCreditedQuota(req.Amount, group).Add(decimal.NewFromInt(int64(promotion.BonusQuota())))) {
		return
	}
	payMoney := getStripePayMoney(float64(req.Amount), group, promotion.PayRate)
	if payMoney <= 0.01 {
		paymentError(c, common.NewMessage("Payment amount is too low"))
		return
	}
	writeTopUpQuote(c, strconv.FormatFloat(payMoney, 'f', 2, 64), promotion, strconv.FormatFloat(getStripePayMoney(float64(req.Amount), group, 1), 'f', 2, 64))
}

func (*StripeAdaptor) RequestPay(c *gin.Context, req *StripePayRequest) {
	if req.PaymentMethod != model.PaymentMethodStripe {
		paymentError(c, common.NewMessage("Unsupported payment channel"))
		return
	}
	if req.Amount < getStripeMinTopup() {
		common.ApiErrorStatus(c, http.StatusOK, common.NewMessage("Top-up amount cannot be less than {{min}}", map[string]any{"min": getStripeMinTopup()}), gin.H{"data": 10})
		return
	}
	if req.Amount > 10000 {
		common.ApiErrorStatus(c, http.StatusOK, common.NewMessage("Top-up amount cannot exceed {{max}}", map[string]any{"max": 10000}), gin.H{"data": 10})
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
	chargedMoney := GetChargedAmount(float64(req.Amount), *user)
	// Stripe takes bonus offers only: its charge is the configured Price ×
	// quantity, which the server cannot lower.
	promotion, err := resolveTopUpPromotion(id, req.Amount, model.PaymentProviderStripe, common.GetTimestamp())
	if err != nil {
		paymentError(c, err)
		return
	}
	if rejectInvalidCreditedQuota(c, id,
		decimal.NewFromFloat(chargedMoney).Mul(decimal.NewFromFloat(common.QuotaPerUnit)).Add(decimal.NewFromInt(int64(promotion.BonusQuota()))),
	) {
		return
	}

	reference := fmt.Sprintf("new-api-ref-%d-%d-%s", user.Id, time.Now().UnixMilli(), randstr.String(4))
	referenceId := "ref_" + common.Sha1([]byte(reference))

	payLink, err := genStripeLink(referenceId, user.StripeCustomer, user.Email, req.Amount, req.SuccessURL, req.CancelURL)
	if err != nil {
		logger.LogError(c.Request.Context(), common.LogText("Stripe failed to create Checkout Session user_id=%d trade_no=%s amount=%d error=%q", id, referenceId, req.Amount, err.Error()))
		paymentError(c, common.NewMessage("Failed to start payment"))
		return
	}

	topUp := &model.TopUp{
		UserId:          id,
		Amount:          req.Amount,
		Money:           chargedMoney,
		TradeNo:         referenceId,
		PaymentMethod:   model.PaymentMethodStripe,
		PaymentProvider: model.PaymentProviderStripe,
		CreateTime:      time.Now().Unix(),
		Status:          common.TopUpStatusPending,
	}
	topUp.SetPromotion(promotion.Applied)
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
			"pay_link": payLink,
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
	logger.LogInfo(ctx, common.LogText("Stripe webhook received request path=%q client_ip=%s signature=%q body=%q", c.Request.RequestURI, c.ClientIP(), signature, string(payload)))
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
	switch event.Type {
	case stripe.EventTypeCheckoutSessionCompleted:
		err = sessionCompleted(ctx, event, callerIp)
	case stripe.EventTypeCheckoutSessionExpired:
		err = sessionExpired(ctx, event)
	case stripe.EventTypeCheckoutSessionAsyncPaymentSucceeded:
		err = sessionAsyncPaymentSucceeded(ctx, event, callerIp)
	case stripe.EventTypeCheckoutSessionAsyncPaymentFailed:
		err = sessionAsyncPaymentFailed(ctx, event, callerIp)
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
// process this time gets a 500, not one that would be refused again.
func paymentCallbackStatus(err error) int {
	if err == nil || model.PaymentOrderRefused(err) {
		return http.StatusOK
	}
	return http.StatusInternalServerError
}

func sessionCompleted(ctx context.Context, event stripe.Event, callerIp string) error {
	customerId := event.GetObjectValue("customer")
	referenceId := event.GetObjectValue("client_reference_id")
	status := event.GetObjectValue("status")
	if "complete" != status {
		logger.LogWarn(ctx, common.LogText("Stripe checkout.completed has unexpected status, ignored trade_no=%s status=%s client_ip=%s", referenceId, status, callerIp))
		return nil
	}

	paymentStatus := event.GetObjectValue("payment_status")
	if paymentStatus != "paid" {
		logger.LogInfo(ctx, common.LogText("Stripe Checkout payment not completed, waiting for async result trade_no=%s payment_status=%s client_ip=%s", referenceId, paymentStatus, callerIp))
		return nil
	}

	return fulfillOrder(ctx, event, referenceId, customerId, callerIp)
}

// sessionAsyncPaymentSucceeded handles delayed payment methods (bank transfer, SEPA, etc.)
// that confirm payment after the checkout session completes.
func sessionAsyncPaymentSucceeded(ctx context.Context, event stripe.Event, callerIp string) error {
	customerId := event.GetObjectValue("customer")
	referenceId := event.GetObjectValue("client_reference_id")
	logger.LogInfo(ctx, common.LogText("Stripe async payment succeeded trade_no=%s client_ip=%s", referenceId, callerIp))

	return fulfillOrder(ctx, event, referenceId, customerId, callerIp)
}

// sessionAsyncPaymentFailed marks orders as failed when delayed payment methods
// ultimately fail (e.g. bank transfer not received, SEPA rejected).
func sessionAsyncPaymentFailed(ctx context.Context, event stripe.Event, callerIp string) error {
	referenceId := event.GetObjectValue("client_reference_id")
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

	if err := model.Recharge(referenceId, customerId, callerIp); err != nil {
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

	// Our orders do not store the subscription they started, but its Checkout
	// Session carries the order number.
	stripe.Key = setting.StripeApiSecret
	sessions := session.List(&stripe.CheckoutSessionListParams{
		ListParams:   stripe.ListParams{Context: ctx},
		Subscription: stripe.String(subscriptionId),
	})
	referenceId := ""
	if sessions.Next() {
		referenceId = sessions.CheckoutSession().ClientReferenceID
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

func sessionExpired(ctx context.Context, event stripe.Event) error {
	referenceId := event.GetObjectValue("client_reference_id")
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

// genStripeLink generates a Stripe Checkout session URL for payment.
// It creates a new checkout session with the specified parameters and returns the payment URL.
//
// Parameters:
//   - referenceId: unique reference identifier for the transaction
//   - customerId: existing Stripe customer ID (empty string if new customer)
//   - email: customer email address for new customer creation
//   - amount: quantity of units to purchase
//   - successURL: custom URL to redirect after successful payment (empty for default)
//   - cancelURL: custom URL to redirect when payment is canceled (empty for default)
//
// Returns the checkout session URL or an error if the session creation fails.
func genStripeLink(referenceId string, customerId string, email string, amount int64, successURL string, cancelURL string) (string, error) {
	if !strings.HasPrefix(setting.StripeApiSecret, "sk_") && !strings.HasPrefix(setting.StripeApiSecret, "rk_") {
		return "", errors.New("invalid Stripe API key")
	}

	stripe.Key = setting.StripeApiSecret

	// Use custom URLs if provided, otherwise use defaults
	if successURL == "" {
		successURL = paymentReturnPath("/usage-logs")
	}
	if cancelURL == "" {
		cancelURL = paymentReturnPath("/wallet")
	}

	params := &stripe.CheckoutSessionParams{
		ClientReferenceID: stripe.String(referenceId),
		SuccessURL:        stripe.String(successURL),
		CancelURL:         stripe.String(cancelURL),
		LineItems: []*stripe.CheckoutSessionLineItemParams{
			{
				Price:    stripe.String(setting.StripePriceId),
				Quantity: stripe.Int64(amount),
			},
		},
		Mode:                stripe.String(string(stripe.CheckoutSessionModePayment)),
		AllowPromotionCodes: stripe.Bool(setting.StripePromotionCodesEnabled),
	}

	if "" == customerId {
		if "" != email {
			params.CustomerEmail = stripe.String(email)
		}

		params.CustomerCreation = stripe.String(string(stripe.CheckoutSessionCustomerCreationAlways))
	} else {
		params.Customer = stripe.String(customerId)
	}

	result, err := session.New(params)
	if err != nil {
		return "", err
	}

	return result.URL, nil
}

func GetChargedAmount(count float64, user model.User) float64 {
	topUpGroupRatio := common.GetTopupGroupRatio(user.Group)
	if topUpGroupRatio == 0 {
		topUpGroupRatio = 1
	}

	return count * topUpGroupRatio
}

func getStripeCreditedQuota(amount int64, group string) decimal.Decimal {
	topUpGroupRatio := common.GetTopupGroupRatio(group)
	if topUpGroupRatio == 0 {
		topUpGroupRatio = 1
	}
	return decimal.NewFromInt(amount).
		Mul(decimal.NewFromFloat(topUpGroupRatio)).
		Mul(decimal.NewFromFloat(common.QuotaPerUnit))
}

// getStripePayMoney is the price a Stripe quote shows; payRate is the
// resolved promotion pay rate (today's amount_discount factor without an
// offer). Stripe itself charges the configured Price × quantity.
func getStripePayMoney(amount float64, group string, payRate float64) float64 {
	if operation_setting.GetQuotaDisplayType() == operation_setting.QuotaDisplayTypeTokens {
		amount = amount / common.QuotaPerUnit
	}
	// Using float64 for monetary calculations is acceptable here due to the small amounts involved
	topupGroupRatio := common.GetTopupGroupRatio(group)
	if topupGroupRatio == 0 {
		topupGroupRatio = 1
	}
	payMoney := amount * setting.StripeUnitPrice * topupGroupRatio * payRate
	return payMoney
}

func getStripeMinTopup() int64 {
	minTopup := setting.StripeMinTopUp
	if operation_setting.GetQuotaDisplayType() == operation_setting.QuotaDisplayTypeTokens {
		minTopup = minTopup * int(common.QuotaPerUnit)
	}
	return int64(minTopup)
}
