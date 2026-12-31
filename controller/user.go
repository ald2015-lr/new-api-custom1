package controller

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/service/authz"
	"github.com/QuantumNous/new-api/setting"
	"github.com/QuantumNous/new-api/setting/operation_setting"

	"github.com/QuantumNous/new-api/constant"

	"github.com/bytedance/gopkg/util/gopool"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

type LoginRequest struct {
	Username          string `json:"username"`
	Password          string `json:"password"`
	PasswordEncrypted string `json:"password_encrypted"`
	EncryptionKeyID   string `json:"encryption_key_id"`
}

func GetPasswordEncryptionKey(c *gin.Context) {
	if !common.PasswordLoginEncryptionEnabled {
		common.ApiSuccess(c, gin.H{"enabled": false})
		return
	}
	keyID, publicKey := common.PasswordEncryptionPublicKey()
	if keyID == "" || publicKey == "" {
		common.ApiErrorT(c, "Database error, please contact the administrator")
		return
	}
	common.ApiSuccess(c, gin.H{
		"enabled":    true,
		"kid":        keyID,
		"public_key": publicKey,
	})
}

func requirePasswordLogin(c *gin.Context) bool {
	common.OptionMapRWMutex.RLock()
	enabled := common.PasswordLoginEnabled
	common.OptionMapRWMutex.RUnlock()
	if !enabled {
		common.ApiErrorT(c, "Password login has been disabled by administrator")
	}
	return enabled
}

// Login signs in with a username or email and a password. In order: the
// captcha (while LoginCaptchaEnabled), the request, the login lockout of the
// typed name and of the account it names (one failure slot is reserved
// before the password is checked), then the password. Wrong passwords, and
// any password of a disabled account, count toward the lockout. Every
// refused attempt writes one audit row.
func Login(c *gin.Context) {
	if !requirePasswordLogin(c) {
		return
	}
	ctx := c.Request.Context()
	var loginRequest LoginRequest
	decodeErr := common.DecodeJson(c.Request.Body, &loginRequest)
	identifier := strings.TrimSpace(loginRequest.Username)
	if common.LoginCaptchaEnabled {
		if code := middleware.CheckRequestCaptcha(c); code != "" {
			middleware.WriteCaptchaRefusal(c, code)
			recordLoginFailureAudit(c, loginFailure{identifier: identifier, reason: "captcha_failed", code: code})
			return
		}
	}
	if decodeErr != nil {
		common.ApiErrorT(c, "Invalid parameters")
		recordLoginFailureAudit(c, loginFailure{identifier: identifier, reason: "invalid_request"})
		return
	}
	password := loginRequest.Password
	if common.PasswordLoginEncryptionEnabled {
		if loginRequest.PasswordEncrypted == "" || loginRequest.EncryptionKeyID == "" {
			common.ApiErrorT(c, "Invalid parameters")
			recordLoginFailureAudit(c, loginFailure{identifier: identifier, reason: "invalid_request"})
			return
		}
		var err error
		password, err = common.DecryptPassword(loginRequest.PasswordEncrypted, loginRequest.EncryptionKeyID)
		if err != nil {
			common.ApiErrorT(c, "Username or password is incorrect, or user has been banned")
			recordLoginFailureAudit(c, loginFailure{identifier: identifier, reason: "invalid_request"})
			return
		}
	}
	if identifier == "" || password == "" {
		common.ApiErrorT(c, "Invalid parameters")
		recordLoginFailureAudit(c, loginFailure{identifier: identifier, reason: "invalid_request"})
		return
	}
	user, err := model.FindPasswordLoginUser(identifier)
	if err != nil {
		// The typed name may be a password, so the log has only its
		// fingerprint, as the audit rows of unknown names do.
		common.SysLog(common.LogText("Login database error (identifier fingerprint %s): %v", auditIdentifierFingerprint(identifier), err))
		common.ApiErrorT(c, "Database error, please contact the administrator")
		return
	}
	userID := 0
	if user != nil {
		userID = user.Id
	}
	attempt, wait := middleware.BeginLoginAttempt(ctx, middleware.LoginLockSubjects(userID, identifier))
	if wait > 0 {
		writeLoginLocked(c, wait)
		recordLoginFailureAudit(c, loginFailure{account: user, identifier: identifier, reason: "locked", waitSeconds: wait, looked: true})
		return
	}
	defer attempt.Release(ctx)
	switch err := user.CheckLoginPassword(password); {
	case err == nil:
		// The right password is not a failure; a completed login clears the
		// counter (writeLoginResponse).
		attempt.Release(ctx)
	case errors.Is(err, model.ErrLoginUserDisabled):
		// Counted like a wrong password, so the moment the lock starts does
		// not reveal whether a disabled account's password is right.
		lockSeconds, started := attempt.Fail(ctx)
		if lockSeconds > 0 {
			writeLoginLocked(c, lockSeconds)
		} else {
			common.ApiErrorT(c, "Username or password is incorrect, or user has been banned")
		}
		recordLoginFailureAudit(c, loginFailure{account: user, identifier: identifier, reason: "disabled",
			waitSeconds: lockSeconds, lockStarted: started, looked: true})
		return
	default:
		lockSeconds, started := attempt.Fail(ctx)
		if lockSeconds > 0 {
			writeLoginLocked(c, lockSeconds)
		} else {
			common.ApiErrorT(c, "Username or password is incorrect, or user has been banned")
		}
		recordLoginFailureAudit(c, loginFailure{account: user, identifier: identifier, reason: "invalid_credentials",
			waitSeconds: lockSeconds, lockStarted: started, looked: true})
		return
	}

	setupLogin(user, nil, c)
}

// loginMethodFromContext 根据请求路径推导登录方式，用于登录审计日志。
func loginMethodFromContext(c *gin.Context) string {
	if method := c.GetString("login_method"); method != "" {
		return method
	}
	switch c.FullPath() {
	case "/api/user/login":
		return "password"
	case "/api/user/login/2fa":
		return "2fa"
	case "/api/user/passkey/login/finish":
		return "passkey"
	case "/api/oauth/wechat":
		return "wechat"
	case "/api/oauth/telegram/login":
		return "telegram"
	case "/api/oauth/:provider":
		if provider := c.Param("provider"); provider != "" {
			return "oauth:" + provider
		}
		return "oauth"
	default:
		return "unknown"
	}
}

// recordLoginAudit 记录登录成功审计日志（对所有用户启用）。登录失败由
// recordLoginFailureAudit / recordLogin2FAFailureAudit 记录（controller/auth_guard.go）。
func recordLoginAudit(user *model.User, c *gin.Context) {
	method := loginMethodFromContext(c)
	ip := c.ClientIP()
	extra := model.AuditOther{
		LoginMethod: method,
		UserAgent:   c.Request.UserAgent(),
	}
	content := fmt.Sprintf("Logged in successfully via %s", method)
	params := map[string]any{
		"method": method,
	}
	if verifiedMethod := c.GetString("login_verification_method"); verifiedMethod != "" {
		params["verification_method"] = verifiedMethod
	}
	model.RecordLoginLog(user.Id, user.Role, user.Username, content, ip, "login", params, extra, c)
}

// recordRegisterAudit records the creation of an account next to the login
// audit entries, with the client IP and user agent, so sign-up abuse can be
// traced later. method is "password" or the login method of the provider.
func recordRegisterAudit(c *gin.Context, user *model.User, method string) {
	params := map[string]any{
		"method":     method,
		"inviter_id": user.InviterId,
	}
	extra := model.AuditOther{
		LoginMethod: method,
		UserAgent:   c.Request.UserAgent(),
	}
	model.RecordLoginLog(user.Id, user.Role, user.Username, auditContentEN("user.register", params), c.ClientIP(), "user.register", params, extra, c)
}

// setupLogin evaluates the shared login policy after primary authentication.
// Only a completed Passkey ceremony may go directly to session issuance. A
// pending legacy GitHub binding rewrite travels inside the challenge and is
// written only when the verification completes.
func setupLogin(user *model.User, migration *service.LegacyGitHubMigration, c *gin.Context) {
	challenge, err := service.StartLoginVerification(user, loginMethodFromContext(c), migration)
	if err == nil && challenge == nil && common.LoginEmailCodeEnabled {
		challenge, err = startLoginEmailStep(c, user)
	}
	if err != nil {
		writeSecurityOperationError(c, err)
		return
	}
	if challenge != nil {
		setAuthNoStore(c)
		common.ApiSuccess(c, challenge)
		return
	}
	setupLoginAtAuthVersion(user, user.AuthVersion, c)
}

func setupLoginAtAuthVersion(user *model.User, expectedAuthVersion int64, c *gin.Context) {
	if user == nil || user.Id <= 0 || user.Status != common.UserStatusEnabled {
		common.ApiErrorT(c, "User has been banned")
		return
	}
	currentUser, err := model.GetSelfUserById(user.Id)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	var bundle *service.AuthBundle
	if expectedAuthVersion > 0 {
		bundle, err = service.CreateLoginSessionAtAuthVersion(
			user.Id,
			expectedAuthVersion,
			loginMethodFromContext(c),
			c.ClientIP(),
			c.Request.UserAgent(),
		)
	} else {
		bundle, err = service.CreateLoginSession(
			user.Id,
			loginMethodFromContext(c),
			c.ClientIP(),
			c.Request.UserAgent(),
		)
	}
	if err != nil {
		writeAuthSessionError(c, err)
		return
	}
	writeLoginResponse(c, currentUser, bundle)
}

func writeLoginResponse(c *gin.Context, user *model.User, bundle *service.AuthBundle) {
	c.Set("login_method", bundle.Session.LoginMethod)
	model.UpdateUserLastLoginAt(user.Id)
	service.WriteRefreshCookie(c, bundle)
	setAuthNoStore(c)
	recordLoginAudit(user, c)
	// Any completed login (password after two-factor verification, if any;
	// passkey; third-party) ends the failure count and the lock of the
	// account and of its names.
	middleware.ClearLoginLockout(c.Request.Context(), user.Id, user.Username, user.Email)
	c.JSON(http.StatusOK, gin.H{
		"message": "",
		"success": true,
		"data": gin.H{
			"access_token":      bundle.AccessToken,
			"token_type":        bundle.TokenType,
			"access_expires_at": bundle.AccessExpiresAt,
			"session":           bundle.Session,
			"user":              buildSelfUserData(user),
		},
	})
}

// Read the registration and email requirements together so a settings change
// cannot make a single request skip verification and still bind an email.
func passwordRegistrationPolicy() (requireEmail bool, err error) {
	common.OptionMapRWMutex.RLock()
	defer common.OptionMapRWMutex.RUnlock()
	if !common.RegisterEnabled {
		return false, common.NewMessage("New user registration has been disabled by administrator")
	}
	if !common.PasswordRegisterEnabled {
		return false, common.NewMessage("Password registration has been disabled by administrator, please use third-party account verification")
	}
	return common.EmailVerificationEnabled, nil
}

func Register(c *gin.Context) {
	requireEmail, err := passwordRegistrationPolicy()
	if err != nil {
		common.ApiError(c, err)
		return
	}
	var user model.User
	if err := common.DecodeJson(c.Request.Body, &user); err != nil {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	user.Username = strings.TrimSpace(user.Username)
	user.Email = model.NormalizeEmail(user.Email)
	if user.Username == "" {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	if err := common.Validate.Struct(&user); err != nil {
		common.ApiErrorT(c, "Invalid input {{error}}", map[string]any{"error": err.Error()})
		return
	}
	verifiedEmail := ""
	if requireEmail {
		if user.Email == "" || user.VerificationCode == "" {
			common.ApiErrorT(c, "Email verification is enabled, please enter email address and verification code")
			return
		}
		// The email policy may have changed since the code was sent.
		if user.Email, err = service.ValidateAccountEmail(user.Email); err != nil {
			writeSecurityOperationError(c, err)
			return
		}
		right, err := model.CheckRegistrationCode(user.Email, user.VerificationCode)
		if err != nil {
			common.ApiErrorT(c, "Database error, please contact the administrator")
			common.SysLog(common.LogText("registration code check failed: %v", err))
			return
		}
		if !right {
			common.ApiErrorT(c, "Verification code is incorrect or has expired")
			return
		}
		if err := model.EnsureEmailAvailable(user.Email, 0); err != nil {
			if errors.Is(err, model.ErrEmailAlreadyTaken) {
				common.ApiErrorT(c, "Email address is already in use")
				return
			}
			common.ApiErrorT(c, "Database error, please contact the administrator")
			return
		}
		verifiedEmail = user.Email
	}
	exist, err := model.CheckUserExistOrDeleted(user.Username, verifiedEmail)
	if err != nil {
		common.ApiErrorT(c, "Database error, please contact the administrator")
		common.SysLog(common.LogText("CheckUserExistOrDeleted error: %v", err))
		return
	}
	if exist {
		common.ApiErrorT(c, "Username already exists or has been deleted")
		return
	}
	// Allow correcting a taken username, then claim the code atomically before insertion.
	if requireEmail {
		consumed, err := model.ConsumeRegistrationCode(verifiedEmail, user.VerificationCode)
		if err != nil {
			common.ApiErrorT(c, "Database error, please contact the administrator")
			common.SysLog(common.LogText("registration code check failed: %v", err))
			return
		}
		if !consumed {
			common.ApiErrorT(c, "Verification code is incorrect or has expired")
			return
		}
	}
	affCode := user.AffCode // this code is the inviter's code, not the user's own code
	inviterId, _ := model.GetUserIdByAffCode(affCode)
	cleanUser := model.User{
		Username:    user.Username,
		Password:    user.Password,
		Email:       verifiedEmail,
		DisplayName: user.Username,
		InviterId:   inviterId,
		Role:        common.RoleCommonUser, // 明确设置角色为普通用户
	}
	if err := cleanUser.Insert(inviterId); err != nil {
		if errors.Is(err, model.ErrEmailAlreadyTaken) {
			common.ApiErrorT(c, "Email address is already in use")
			return
		}
		common.ApiError(c, err)
		return
	}
	recordRegisterAudit(c, &cleanUser, "password")

	// 获取插入后的用户ID
	var insertedUser model.User
	if err := model.DB.Where("username = ?", cleanUser.Username).First(&insertedUser).Error; err != nil {
		common.ApiErrorT(c, "User registration failed or user ID retrieval failed")
		return
	}
	if requireEmail {
		// The first sign-in follows at once; its code would be the second mail.
		trustLoginBrowser(c, insertedUser.Id, insertedUser.AuthVersion, insertedUser.Email)
	}
	// 生成默认令牌
	if constant.GenerateDefaultToken {
		key, err := common.GenerateKey()
		if err != nil {
			common.ApiErrorT(c, "Failed to generate default token")
			common.SysLog(common.LogText("failed to generate token key: %s", err.Error()))
			return
		}
		// 生成默认令牌
		token := model.Token{
			UserId:             insertedUser.Id, // 使用插入后的用户ID
			Name:               i18n.T(c, i18n.MsgUserDefaultTokenName, map[string]any{"Username": cleanUser.Username}),
			Key:                key,
			CreatedTime:        common.GetTimestamp(),
			AccessedTime:       common.GetTimestamp(),
			ExpiredTime:        -1,     // 永不过期
			RemainQuota:        500000, // 示例额度
			UnlimitedQuota:     true,
			ModelLimitsEnabled: false,
		}
		token.AllowUserQuotaQuery = true
		if setting.DefaultUseAutoGroup {
			token.Group = "auto"
		}
		if err := token.Insert(); err != nil {
			common.ApiErrorT(c, "Failed to create default token")
			return
		}
	}

	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "",
	})
	return
}

// adminUserView is a user in an administrator's list or detail view. What
// another user used and how many requests he sent are left out for a viewer who
// may not see the totals of the site.
type adminUserView struct {
	*model.User
	UsedQuota    *int `json:"used_quota,omitempty"`
	RequestCount *int `json:"request_count,omitempty"`
}

// adminUserViews prepares users for an administrator's list or detail
// view: role-10 users get admin_role (admin or deputy), every user gets the
// stored access_restrictions, and the Stripe customer id is blanked for a
// viewer without billing:read. Call it after the users were read, never inside
// a transaction.
func adminUserViews(c *gin.Context, users ...*model.User) ([]adminUserView, error) {
	adminIDs := make([]int, 0, len(users))
	for _, user := range users {
		if user.Role == common.RoleAdminUser {
			adminIDs = append(adminIDs, user.Id)
		}
	}
	deputies, err := authz.DeputyUserIDs(adminIDs)
	if err != nil {
		return nil, err
	}
	hideStripeCustomer := !authz.Can(c.GetInt("id"), c.GetInt("role"), authz.BillingRead)
	totals := canSeeSiteTotals(c)
	views := make([]adminUserView, 0, len(users))
	for _, user := range users {
		if user.Role == common.RoleAdminUser {
			user.AdminRole = authz.BuiltInRoleAdmin
			if deputies[user.Id] {
				user.AdminRole = authz.BuiltInRoleDeputy
			}
		}
		if hideStripeCustomer {
			user.StripeCustomer = ""
		}
		restrictions := model.ParseUserAccessRestrictions(user.Id, user.AccessRestrictions)
		user.AccessRestrictionsView = &restrictions
		view := adminUserView{User: user}
		if totals || user.Id == c.GetInt("id") {
			view.UsedQuota, view.RequestCount = &user.UsedQuota, &user.RequestCount
		}
		views = append(views, view)
	}
	return views, nil
}

func GetAllUsers(c *gin.Context) {
	// The inviter and admin role filters belong to the search query.
	if c.Query("inviter_id") != "" || c.Query("admin_role") != "" {
		SearchUsers(c)
		return
	}
	pageInfo := common.GetPageQuery(c)
	sortOptions := model.NewUserSortOptions(c.Query("sort_by"), c.Query("sort_order"))
	users, total, err := model.GetAllUsers(pageInfo, sortOptions)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	views, err := adminUserViews(c, users...)
	if err != nil {
		common.ApiError(c, err)
		return
	}

	pageInfo.SetTotal(int(total))
	pageInfo.SetItems(views)

	common.ApiSuccess(c, pageInfo)
	return
}

func SearchUsers(c *gin.Context) {
	keyword := c.Query("keyword")
	group := c.Query("group")
	var role *int
	if roleStr := c.Query("role"); roleStr != "" {
		if parsed, err := strconv.Atoi(roleStr); err == nil {
			role = &parsed
		}
	}
	var status *int
	if statusStr := c.Query("status"); statusStr != "" {
		if parsed, err := strconv.Atoi(statusStr); err == nil {
			status = &parsed
		}
	}
	var inviterId *int
	if inviterStr := c.Query("inviter_id"); inviterStr != "" {
		if parsed, err := strconv.Atoi(inviterStr); err == nil && parsed > 0 {
			inviterId = &parsed
		}
	}
	pageInfo := common.GetPageQuery(c)
	// admin_role narrows role-10 users to full admins or deputy admins; other
	// values are ignored like an unparsable role.
	var idScope model.UserIDScope
	if adminRole := c.Query("admin_role"); adminRole == authz.BuiltInRoleAdmin || adminRole == authz.BuiltInRoleDeputy {
		adminLevel := common.RoleAdminUser
		role = &adminLevel
		deputies, err := authz.AllDeputyUserIDs()
		if err != nil {
			common.ApiError(c, err)
			return
		}
		if adminRole == authz.BuiltInRoleAdmin {
			idScope.Except = deputies
		} else if len(deputies) == 0 {
			pageInfo.SetTotal(0)
			pageInfo.SetItems([]*model.User{})
			common.ApiSuccess(c, pageInfo)
			return
		} else {
			idScope.Only = deputies
		}
	}
	sortOptions := model.NewUserSortOptions(c.Query("sort_by"), c.Query("sort_order"))
	users, total, err := model.SearchUsers(keyword, group, role, status, inviterId, idScope, pageInfo.GetStartIdx(), pageInfo.GetPageSize(), sortOptions)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	views, err := adminUserViews(c, users...)
	if err != nil {
		common.ApiError(c, err)
		return
	}

	pageInfo.SetTotal(int(total))
	pageInfo.SetItems(views)
	common.ApiSuccess(c, pageInfo)
	return
}

func canManageTargetRole(myRole int, targetRole int) bool {
	return myRole == common.RoleRootUser || myRole > targetRole
}

// requireCredentialResetPermission refuses to reset another user's password,
// 2FA or passkey, or to change the email address the password reset links go to,
// unless the operator may view recharge records (billing:read). A reset lets the
// operator sign in as that user and read the user's own top-up orders and
// recharge logs, so a deputy admin, and an admin whose recharge permissions root
// removed, never resets them. Clearing a sign-in binding stays allowed: it
// removes a way to sign in and never adds one.
func requireCredentialResetPermission(c *gin.Context) bool {
	if authz.Can(c.GetInt("id"), c.GetInt("role"), authz.BillingRead) {
		return true
	}
	common.ApiErrorStatus(c, http.StatusForbidden, common.NewMessage("Unauthorized, insufficient privileges"))
	return false
}

func GetUser(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		common.ApiError(c, err)
		return
	}
	user, err := model.GetUserById(id, false)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	myRole := c.GetInt("role")
	if !canManageTargetRole(myRole, user.Role) {
		common.ApiErrorT(c, "No permission to access users of same or higher level")
		return
	}
	user.AdminPermissions = authz.Capabilities(user.Id, user.Role)
	views, err := adminUserViews(c, user)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "",
		"data":    views[0],
	})
	return
}

type TransferAffQuotaRequest struct {
	Quota int `json:"quota" binding:"required"`
}

func TransferAffQuota(c *gin.Context) {
	if !requirePaymentCompliance(c) {
		return
	}

	id := c.GetInt("id")
	user, err := model.GetUserById(id, true)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	tran := TransferAffQuotaRequest{}
	if err := c.ShouldBindJSON(&tran); err != nil {
		common.ApiError(c, err)
		return
	}
	err = user.TransferAffQuotaToQuota(tran.Quota)
	var message *common.Message
	if errors.As(err, &message) {
		common.ApiError(c, err)
		return
	}
	if err != nil {
		common.ApiErrorT(c, "Transfer failed {{error}}", map[string]any{"error": err.Error()})
		return
	}
	common.ApiSuccessT(c, "Transfer successful", nil)
}

func GetAffCode(c *gin.Context) {
	id := c.GetInt("id")
	user, err := model.GetUserById(id, true)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	if user.AffCode == "" {
		user.AffCode = model.NewAffCode()
		if err := user.Update(false); err != nil {
			common.ApiError(c, model.ExplainTakenAccountValue(err))
			return
		}
	}
	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "",
		"data":    user.AffCode,
	})
	return
}

func GetSelf(c *gin.Context) {
	id := c.GetInt("id")
	userRole := c.GetInt("role")
	user, err := model.GetSelfUserById(id)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	responseData := buildSelfUserData(user)
	// The authenticated role is loaded from GetUserCache. It should equal the
	// row role, but use it for capabilities so GetSelf and login/refresh remain
	// consistent with the authorization decision made for this request.
	permissions := calculateUserPermissions(userRole)
	permissions["admin_permissions"] = authz.Capabilities(id, userRole)
	responseData["permissions"] = permissions

	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "",
		"data":    responseData,
	})
	return
}

// buildSelfUserData is the single safe dashboard-user DTO used by GetSelf,
// login and refresh. It intentionally excludes password, management PAT and
// administrator-only remarks.
func buildSelfUserData(user *model.User) map[string]any {
	userSetting := user.GetSetting()
	permissions := calculateUserPermissions(user.Role)
	permissions["admin_permissions"] = authz.Capabilities(user.Id, user.Role)
	data := map[string]any{
		"id":                user.Id,
		"username":          user.Username,
		"display_name":      user.DisplayName,
		"has_password":      user.HasPassword,
		"role":              user.Role,
		"status":            user.Status,
		"email":             user.Email,
		"github_id":         user.GitHubId,
		"discord_id":        user.DiscordId,
		"oidc_id":           user.OidcId,
		"wechat_id":         user.WeChatId,
		"telegram_id":       user.TelegramId,
		"group":             user.Group,
		"quota":             user.Quota,
		"used_quota":        user.UsedQuota,
		"request_count":     user.RequestCount,
		"aff_code":          user.AffCode,
		"aff_count":         user.AffCount,
		"aff_quota":         user.AffQuota,
		"aff_history_quota": user.AffHistoryQuota,
		"inviter_id":        user.InviterId,
		"linux_do_id":       user.LinuxDOId,
		"setting":           user.Setting,
		"stripe_customer":   user.StripeCustomer,
		"sidebar_modules":   userSetting.SidebarModules, // 正确提取sidebar_modules字段
		"permissions":       permissions,
	}
	// The popup revision this account last closed; left out when it cannot
	// be read, and the client then counts it as none.
	seenRevision, err := model.GetNoticePopupSeenRevision(user.Id)
	if err != nil {
		common.SysError(common.LogText("failed to read the notice popup acknowledgement of user %d: %s", user.Id, err.Error()))
	} else {
		data["notice_popup_seen_revision"] = seenRevision
	}
	// admin_role only labels the account; what it may do comes from the
	// capabilities, which fail closed on their own.
	if user.Role == common.RoleAdminUser {
		deputy, err := authz.IsDeputy(user.Id)
		if err != nil {
			common.SysError(common.LogText("failed to read the deputy admin assignment of user %d: %s", user.Id, err.Error()))
			return data
		}
		data["admin_role"] = authz.BuiltInRoleAdmin
		if deputy {
			data["admin_role"] = authz.BuiltInRoleDeputy
		}
	}
	return data
}

// 计算用户权限的辅助函数
func calculateUserPermissions(userRole int) map[string]any {
	permissions := map[string]any{}

	// 根据用户角色计算权限
	if userRole == common.RoleRootUser {
		// 超级管理员不需要边栏设置功能
		permissions["sidebar_settings"] = false
		permissions["sidebar_modules"] = map[string]any{}
	} else if userRole == common.RoleAdminUser {
		// 管理员可以设置边栏；管理员区域的各项按 admin_permissions 显示，这里不再限制
		permissions["sidebar_settings"] = true
		permissions["sidebar_modules"] = map[string]any{}
	} else {
		// 普通用户只能设置个人功能，不包含管理员区域
		permissions["sidebar_settings"] = true
		permissions["sidebar_modules"] = map[string]any{
			"admin": false, // 普通用户不能访问管理员区域
		}
	}

	return permissions
}

// 根据用户角色生成默认的边栏配置
func generateDefaultSidebarConfig(userRole int) string {
	defaultConfig := map[string]any{}

	// 聊天区域 - 所有用户都可以访问
	defaultConfig["chat"] = map[string]any{
		"enabled":    true,
		"playground": true,
		"chat":       true,
	}

	// 控制台区域 - 所有用户都可以访问
	defaultConfig["console"] = map[string]any{
		"enabled":    true,
		"detail":     true,
		"token":      true,
		"log":        true,
		"midjourney": true,
		"task":       true,
	}

	// 个人中心区域 - 所有用户都可以访问
	defaultConfig["personal"] = map[string]any{
		"enabled":  true,
		"topup":    true,
		"personal": true,
	}

	// 管理员区域：管理员与超级管理员相同，各项另按 admin_permissions 显示
	if userRole == common.RoleAdminUser || userRole == common.RoleRootUser {
		defaultConfig["admin"] = map[string]any{
			"enabled":    true,
			"channel":    true,
			"models":     true,
			"redemption": true,
			"user":       true,
			"setting":    true,
		}
	}
	// 普通用户不包含admin区域

	// 转换为JSON字符串
	configBytes, err := common.Marshal(defaultConfig)
	if err != nil {
		common.SysLog(common.LogText("failed to generate the default sidebar config: %s", err.Error()))
		return ""
	}

	return string(configBytes)
}

// GetUserModels lists the models the signed-in user can use in group (all
// usable groups when empty). Groups and models an administrator denied the
// user are left out; a denied group lists nothing.
func GetUserModels(c *gin.Context) {
	user, err := model.GetUserCache(c.GetInt("id"))
	if err != nil {
		common.ApiError(c, err)
		return
	}
	restrictions := user.GetAccessRestrictions()
	groups := service.GetUserUsableGroups(user.Group)
	group := c.Query("group")
	var groupsToQuery []string
	switch {
	case group == "":
		for g := range groups {
			if !restrictions.DeniesGroup(g) {
				groupsToQuery = append(groupsToQuery, g)
			}
		}
	case group == "auto":
		if _, ok := groups[group]; ok {
			groupsToQuery = slices.DeleteFunc(service.GetUserAutoGroup(user.Group), restrictions.DeniesGroup)
		}
	default:
		if _, ok := groups[group]; ok && !restrictions.DeniesGroup(group) {
			groupsToQuery = []string{group}
		}
	}
	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "",
		"data":    service.FilterUserDeniedModels(restrictions, service.GetGroupsEnabledModelsCached(groupsToQuery)),
	})
}

func UpdateUser(c *gin.Context) {
	var updatedUser model.User
	err := common.DecodeJson(c.Request.Body, &updatedUser)
	if err != nil || updatedUser.Id == 0 {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	updatedUser.Username = strings.TrimSpace(updatedUser.Username)
	if updatedUser.Username == "" {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	if err := common.Validate.StructExcept(&updatedUser, "Password"); err != nil {
		common.ApiErrorT(c, "Invalid input {{error}}", map[string]any{"error": err.Error()})
		return
	}
	originUser, err := model.GetUserById(updatedUser.Id, false)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	if updatedUser.Role != common.RoleGuestUser && updatedUser.Role != originUser.Role {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	updatedUser.Role = originUser.Role
	myRole := c.GetInt("role")
	if !canManageTargetRole(myRole, originUser.Role) {
		common.ApiErrorT(c, "No permission to update users of same or higher permission level")
		return
	}
	// Absent or null access_restrictions keep the stored value; an object
	// replaces it. The user's group after this update cannot be denied.
	var restrictions model.UserAccessRestrictions
	encodedRestrictions := originUser.AccessRestrictions
	if updatedUser.AccessRestrictionsView != nil {
		restrictions, encodedRestrictions, err = service.NormalizeUserAccessRestrictions(*updatedUser.AccessRestrictionsView, updatedUser.Group)
		if err != nil {
			common.ApiError(c, err)
			return
		}
	}
	updatePassword := updatedUser.Password != ""
	if updatePassword && !requireCredentialResetPermission(c) {
		return
	}
	auditParams := map[string]any{
		"username": originUser.Username,
		"id":       updatedUser.Id,
	}
	// Resetting a password or rewriting the admin permission matrix changes what
	// the managed account can do or who can sign in to it.
	if updatePassword || updatedUser.AdminPermissions != nil {
		authorization := requireAdminUserProof(c, service.VerificationScopeAdminUserUpdate, service.AdminUserContext{UserID: updatedUser.Id})
		if authorization == nil {
			return
		}
		auditParams["verification_method"] = authorization.Method
		auditParams["password_reset"] = updatePassword
		auditParams["admin_permissions_updated"] = updatedUser.AdminPermissions != nil
	}
	if encodedRestrictions != originUser.AccessRestrictions {
		auditParams["access_restrictions_updated"] = true
		auditParams["denied_group_count"] = len(restrictions.DeniedGroups)
		auditParams["denied_model_count"] = len(restrictions.DeniedModels)
	}
	authzTouched := false
	if err := model.DB.Transaction(func(tx *gorm.DB) error {
		if err := updatedUser.EditWithTx(tx, updatePassword); err != nil {
			return err
		}
		if updatedUser.AccessRestrictionsView != nil {
			if err := model.UpdateUserAccessRestrictionsWithTx(tx, updatedUser.Id, encodedRestrictions); err != nil {
				return err
			}
		}
		touched, err := updateAdminPermissionsForUserInTx(c, tx, updatedUser.Id, originUser.Role, updatedUser.AdminPermissions)
		authzTouched = touched
		return err
	}); err != nil {
		common.ApiError(c, err)
		return
	}
	if authzTouched {
		model.BumpSyncTopic(model.SyncTopicAuthz)
		if err := authz.ReloadPolicy(); err != nil {
			common.ApiError(c, err)
			return
		}
	}
	if updatedUser.AuthVersion > originUser.AuthVersion {
		if _, err := model.RevokeAllUserSessions(updatedUser.Id, "admin_user_update"); err != nil {
			common.ApiError(c, err)
			return
		}
	}
	if err := model.PublishUserAuthCache(updatedUser.Id); err != nil {
		common.ApiError(c, err)
		return
	}
	recordManageAuditFor(c, updatedUser.Id, "user.update", auditParams)
	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "",
	})
	return
}

func AdminClearUserBinding(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}

	bindingType := strings.ToLower(strings.TrimSpace(c.Param("binding_type")))
	if bindingType == "" {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}

	user, err := model.GetUserById(id, false)
	if err != nil {
		common.ApiError(c, err)
		return
	}

	myRole := c.GetInt("role")
	if !canManageTargetRole(myRole, user.Role) {
		common.ApiErrorT(c, "No permission to access users of same or higher level")
		return
	}
	authorization := requireAdminUserProof(c, service.VerificationScopeAdminUserBindingClear, service.AdminUserBindingContext{UserID: user.Id, BindingType: bindingType})
	if authorization == nil {
		return
	}

	if bindingType == "email" {
		err = replaceUserEmail(c, user, "", authorization.Method)
	} else if err = user.ClearBinding(bindingType); err == nil {
		recordManageAuditFor(c, user.Id, "user.binding_clear", map[string]any{
			"bindingType":         bindingType,
			"username":            user.Username,
			"verification_method": authorization.Method,
		})
	}
	if err != nil {
		common.ApiError(c, err)
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "success",
	})
}

type adminUserEmailRequest struct {
	Email *string `json:"email"` // nil is a malformed request, "" removes the address
}

// AdminUpdateUserEmail replaces the email address of another user, or removes
// it with an empty one, for a person who can no longer read the old mailbox:
// the change on the security page needs a code from there. Password reset links
// go to this address, so it takes everything a password reset by an
// administrator takes (requireCredentialResetPermission), and the proof names
// the user and the new address. Operators change their own address on the
// security page, where the new mailbox has to confirm it.
//
// The sessions of the user stay, as after the change on the security page and
// after AdminClearUserBinding: an address does not sign anybody in, and it is
// mostly the owner who is signed in. Who suspects a stolen account resets the
// password or disables it, which ends them.
func AdminUpdateUserEmail(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	var request adminUserEmailRequest
	if err != nil || common.DecodeJson(c.Request.Body, &request) != nil || request.Email == nil {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	user, err := model.GetUserById(id, false)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	if !canManageTargetRole(c.GetInt("role"), user.Role) {
		common.ApiErrorT(c, "No permission to update users of same or higher permission level")
		return
	}
	if user.Id == c.GetInt("id") {
		common.ApiErrorT(c, "Change your own email address in Security & Access.")
		return
	}
	if !requireCredentialResetPermission(c) {
		return
	}
	email := strings.TrimSpace(*request.Email)
	if email != "" {
		if email, err = service.ValidateAccountEmail(email); err != nil {
			writeSecurityOperationError(c, err)
			return
		}
	}
	authorization := requireAdminUserProof(c, service.VerificationScopeAdminUserEmailUpdate, service.AdminUserEmailContext{UserID: user.Id, Email: email})
	if authorization == nil {
		return
	}
	err = replaceUserEmail(c, user, email, authorization.Method)
	if errors.Is(err, model.ErrEmailAlreadyTaken) {
		writeSecurityOperationError(c, err)
		return
	}
	if err != nil {
		common.ApiError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "message": "", "data": gin.H{"email": email}})
}

// replaceUserEmail gives user the address an administrator chose, or none for an
// empty one, tells the old mailbox and records both addresses. Every way for an
// administrator to touch an address goes through it: AdminUpdateUserEmail and
// the email binding of AdminClearUserBinding, or else a removal there followed
// by a new address would be a change nobody hears of.
func replaceUserEmail(c *gin.Context, user *model.User, email, verificationMethod string) error {
	previous, err := model.ReplaceUserEmail(user.Id, email)
	if err != nil {
		return err
	}
	if model.NormalizeEmail(previous) == email {
		return nil // nothing changed: the request itself is recorded
	}

	// The change is stored: what fails from here on is only logged.
	if err := model.PublishUserAuthCache(user.Id); err != nil {
		common.SysError(common.LogText("failed to publish the auth cache of user %d: %v", user.Id, err))
	}
	auditParams := map[string]any{
		"username": user.Username, "id": user.Id, "from": "-", "to": "-", "verification_method": verificationMethod,
	}
	if previous != "" {
		auditParams["from"] = common.MaskEmailMiddle(previous)
	}
	if email != "" {
		auditParams["to"] = common.MaskEmailMiddle(email)
	}
	recordManageAuditFor(c, user.Id, "user.email_change", auditParams)

	// The old mailbox learns that the address changed, not the new one. In the
	// background, so a slow or failing mail server does not hold up the answer,
	// and in the user's language: the request states the administrator's.
	event := i18n.MsgSecurityEventEmailChangedByAdmin
	if email == "" {
		event = i18n.MsgSecurityEventEmailRemovedByAdmin
	}
	lang := model.GetUserLanguage(user.Id)
	gopool.Go(func() {
		if err := service.NotifyAccountSecurityChange(lang, previous, event); err != nil {
			common.SysError(common.LogText("email change by an administrator: could not send the notice to the old address of user %d: %s", user.Id, err.Error()))
		}
	})
	return nil
}

func UpdateSelf(c *gin.Context) {
	var requestData map[string]any
	if err := common.DecodeJson(c.Request.Body, &requestData); err != nil {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}

	passwordRequested := false
	if value, exists := requestData["password"]; exists && value != nil {
		password, isString := value.(string)
		passwordRequested = !isString || password != ""
	}
	succeeded, notificationFailed := false, false
	if passwordRequested {
		defer func() {
			recordUserSecurityAudit(c, c.GetInt("id"), "user.password_change", map[string]any{"success": succeeded, "notification_failed": notificationFailed})
		}()
	}
	// 检查是否是用户设置更新请求 (sidebar_modules 或 language)
	if sidebarModules, sidebarExists := requestData["sidebar_modules"]; sidebarExists && !passwordRequested {
		userId := c.GetInt("id")
		user, err := model.GetUserById(userId, false)
		if err != nil {
			common.ApiError(c, err)
			return
		}

		// 获取当前用户设置
		currentSetting := user.GetSetting()

		// 更新sidebar_modules字段
		if sidebarModulesStr, ok := sidebarModules.(string); ok {
			currentSetting.SidebarModules = sidebarModulesStr
		}

		if err := model.UpdateUserSetting(user.Id, currentSetting); err != nil {
			common.ApiErrorT(c, "Update failed")
			return
		}

		common.ApiSuccessT(c, "Update successful", nil)
		return
	}

	// 检查是否是语言偏好更新请求
	if language, langExists := requestData["language"]; langExists && !passwordRequested {
		userId := c.GetInt("id")
		user, err := model.GetUserById(userId, false)
		if err != nil {
			common.ApiError(c, err)
			return
		}

		// 获取当前用户设置
		currentSetting := user.GetSetting()

		// 更新language字段
		if langStr, ok := language.(string); ok {
			currentSetting.Language = langStr
		}

		if err := model.UpdateUserSetting(user.Id, currentSetting); err != nil {
			common.ApiErrorT(c, "Update failed")
			return
		}

		common.ApiSuccessT(c, "Update successful", nil)
		return
	}

	// 原有的用户信息更新逻辑
	var user model.User
	requestDataBytes, err := common.Marshal(requestData)
	if err != nil {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	if err = common.Unmarshal(requestDataBytes, &user); err != nil {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}

	if err := common.Validate.StructExcept(&user, "Password"); err != nil {
		common.ApiErrorT(c, "Invalid input")
		return
	}

	cleanUser := model.User{
		Id:          c.GetInt("id"),
		Username:    user.Username,
		Password:    user.Password,
		DisplayName: user.DisplayName,
	}
	if user.Password != "" {
		identity, ok := middleware.GetStepUpIdentity(c)
		if !ok {
			writeSecurityOperationError(c, service.ErrAuthTokenInvalid)
			return
		}
		current, err := model.GetUserById(identity.UserID, true)
		if err != nil {
			writeSecurityOperationError(c, err)
			return
		}
		firstPassword := current.Password == ""
		scope := service.VerificationScopePasswordChange
		if firstPassword {
			scope = service.VerificationScopePasswordSet
		}
		if middleware.RequireSecurityProof(c, service.VerificationOperation{Scope: scope}) == nil {
			return
		}
		cleanUser.OriginalPassword = user.OriginalPassword
		if err := model.ChangeUserPassword(identity, &cleanUser, firstPassword); err != nil {
			writeSecurityOperationError(c, err)
			return
		}
		succeeded = true
		// The mail can take seconds. Until this session has moved on, a request
		// of another tab would end it.
		var bundle *service.AuthBundle
		if err = model.PublishUserAuthCache(cleanUser.Id); err == nil {
			bundle, err = service.AdvanceCurrentSessionToUserVersion(identity, "password_changed")
		}
		notificationFailed = service.NotifyAccountSecurityChange(service.AccountMailLanguage(c, current.Id), current.Email, i18n.MsgSecurityEventPasswordUpdated) != nil
		if err != nil {
			writeSecurityOperationError(c, err)
			return
		}
		data := authRotationData(bundle)
		data["has_password"] = true
		data["notification_warning"] = notificationFailed
		c.JSON(http.StatusOK, gin.H{
			"success": true,
			"message": "",
			"data":    data,
		})
		return
	}
	if err := cleanUser.Update(false); err != nil {
		common.ApiError(c, err)
		return
	}

	c.JSON(http.StatusOK, gin.H{"success": true, "message": ""})
	return
}

// changeUserStatus enables or disables an account the operator was authorized
// and verified for, and records the audit entry. Enabling also releases an
// active invite abuse ban: the account is exempt from the rule from now on.
func changeUserStatus(c *gin.Context, user *model.User, action string, verificationMethod string) error {
	previousStatus := user.Status
	user.Status = common.UserStatusDisabled
	releaseBan := func(tx *gorm.DB) error { return nil }
	if action == "enable" {
		user.Status = common.UserStatusEnabled
		releaseBan = func(tx *gorm.DB) error {
			_, err := model.ReleaseInviteAbuseBan(tx, user.Id, c.GetInt("id"))
			return err
		}
	}
	// Update publishes the new user hash and revokes the browser sessions.
	// Only the access token and relay token caches need an explicit
	// invalidation; deleting the user hash here would discard the freshly
	// published auth-version floor.
	if err := user.Update(false, releaseBan); err != nil {
		// Update also fails after its commit, when it cannot publish the user
		// or end the sessions. The change then stands, and the new status and
		// authentication version already decide every request.
		var saved model.User
		if readErr := model.DB.Select("status").First(&saved, user.Id).Error; readErr != nil || user.Status == previousStatus || saved.Status != user.Status {
			return err
		}
		common.SysError(common.LogText("the status of user %d was changed, but its cache or sessions were not updated: %v", user.Id, err))
	}
	if err := model.InvalidateUserTokensCache(user.Id); err != nil {
		common.SysLog(common.LogText("failed to invalidate tokens cache for user %d: %s", user.Id, err.Error()))
	}
	recordManageAuditRow(c, user.Id, "user.manage", map[string]any{
		"action":              action,
		"username":            user.Username,
		"id":                  user.Id,
		"verification_method": verificationMethod,
	})
	return nil
}

// deleteUserAccount permanently deletes an account the operator was
// authorized and verified for, and records the audit entry. The caller
// reloads the authorization policy afterwards (reloadAuthzAfterUserDeletion).
func deleteUserAccount(c *gin.Context, user *model.User, verificationMethod string) error {
	// A database can hand the id out again (MySQL 5.7 derives AUTO_INCREMENT
	// from MAX(id) after a restart), so the user's authorization rows go in the
	// delete transaction: a leftover allow override would grant the next
	// account with this id permissions (only a leftover deputy assignment
	// would restrict it).
	deleted := model.User{Id: user.Id}
	revokedAccessTokens, err := deleted.HardDelete(func(tx *gorm.DB) error {
		return authz.ClearUserAuthorizationInTx(tx, user.Id)
	})
	if err != nil {
		return err
	}
	recordManageAuditRow(c, user.Id, "user.delete", map[string]any{
		"username":              user.Username,
		"id":                    user.Id,
		"verification_method":   verificationMethod,
		"revoked_access_tokens": revokedAccessTokens,
	})
	return nil
}

func reloadAuthzAfterUserDeletion() {
	model.BumpSyncTopic(model.SyncTopicAuthz)
	if err := authz.ReloadPolicy(); err != nil {
		common.SysError(common.LogText("failed to reload authz policy: %s", err.Error()))
	}
}

func DeleteUser(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		common.ApiError(c, err)
		return
	}
	originUser, err := model.GetUserById(id, false)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	myRole := c.GetInt("role")
	if myRole <= originUser.Role {
		common.ApiErrorT(c, "No permission to update users of same or higher permission level")
		return
	}
	authorization := requireAdminUserProof(c, service.VerificationScopeAdminUserDelete, service.AdminUserContext{UserID: originUser.Id})
	if authorization == nil {
		return
	}
	if err := deleteUserAccount(c, originUser, authorization.Method); err != nil {
		common.ApiError(c, err)
		return
	}
	markAuditLogged(c)
	reloadAuthzAfterUserDeletion()
	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "",
	})
	return
}

func DeleteSelf(c *gin.Context) {
	setAuthNoStore(c)
	succeeded := false
	var revokedAccessTokens int64
	defer func() {
		params := map[string]any{"success": succeeded}
		if succeeded {
			params["revoked_access_tokens"] = revokedAccessTokens
		}
		recordUserSecurityAudit(c, c.GetInt("id"), "user.account_delete", params)
	}()
	if middleware.RequireSecurityProof(c, service.VerificationOperation{Scope: service.VerificationScopeAccountDelete}) == nil {
		return
	}
	identity, _ := middleware.GetStepUpIdentity(c)
	var err error
	if revokedAccessTokens, err = model.DeleteUserForSession(identity); err != nil {
		if errors.Is(err, model.ErrCannotDeleteRootUser) {
			common.ApiErrorT(c, "Cannot delete super administrator account")
			return
		}
		writeSecurityOperationError(c, err)
		return
	}
	succeeded = true
	service.ClearRefreshCookie(c)
	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "",
		"data":    gin.H{},
	})
}

func CreateUser(c *gin.Context) {
	var user model.User
	err := common.DecodeJson(c.Request.Body, &user)
	user.Username = strings.TrimSpace(user.Username)
	if err != nil || user.Username == "" || user.Password == "" {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	if err := common.Validate.Struct(&user); err != nil {
		common.ApiErrorT(c, "Invalid input {{error}}", map[string]any{"error": err.Error()})
		return
	}
	if !common.IsValidateRole(user.Role) {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	// admin_role picks the kind of a new administrator: empty or "admin" is a
	// full admin, "deputy" a deputy admin, which only exists at role 10.
	deputy := false
	switch user.AdminRole {
	case "", authz.BuiltInRoleAdmin:
	case authz.BuiltInRoleDeputy:
		if user.Role != common.RoleAdminUser {
			common.ApiErrorT(c, "Invalid parameters")
			return
		}
		deputy = true
	default:
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	if user.DisplayName == "" {
		user.DisplayName = user.Username
	}
	myRole := c.GetInt("role")
	if user.Role >= myRole {
		common.ApiErrorT(c, "Cannot create users with permission level equal to or higher than yourself")
		return
	}
	auditParams := map[string]any{"role": user.Role}
	createContext := service.AdminUserCreateContext{Role: user.Role}
	if deputy {
		auditParams["admin_role"] = authz.BuiltInRoleDeputy
		createContext.AdminRole = authz.BuiltInRoleDeputy
	}
	// Creating an administrator grants privilege just like promoting one.
	if user.Role >= common.RoleAdminUser {
		authorization := requireAdminUserProof(c, service.VerificationScopeAdminUserCreate, createContext)
		if authorization == nil {
			return
		}
		auditParams["verification_method"] = authorization.Method
	}
	// Even for admin users, we cannot fully trust them!
	cleanUser := model.User{
		Username:    user.Username,
		Password:    user.Password,
		DisplayName: user.DisplayName,
		Role:        user.Role, // 保持管理员设置的角色
	}
	authzTouched := false
	if err := model.DB.Transaction(func(tx *gorm.DB) error {
		if err := cleanUser.InsertWithTx(tx, 0); err != nil {
			return err
		}
		// Assigned first, so the permission matrix below is checked against it.
		if deputy {
			if err := authz.AssignDeputyInTx(tx, cleanUser.Id); err != nil {
				return err
			}
		}
		touched, err := updateAdminPermissionsForUserInTx(c, tx, cleanUser.Id, cleanUser.Role, user.AdminPermissions)
		authzTouched = touched || deputy
		return err
	}); err != nil {
		common.ApiError(c, err)
		return
	}
	if authzTouched {
		model.BumpSyncTopic(model.SyncTopicAuthz)
		if err := authz.ReloadPolicy(); err != nil {
			common.ApiError(c, err)
			return
		}
	}
	cleanUser.FinishInsert(0)

	auditParams["username"] = cleanUser.Username
	recordManageAuditFor(c, cleanUser.Id, "user.create", auditParams)
	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "",
	})
	return
}

func updateAdminPermissionsForUserInTx(c *gin.Context, tx *gorm.DB, userID int, userRole int, permissions map[string]map[string]bool) (bool, error) {
	if permissions == nil {
		if userRole < common.RoleAdminUser && c.GetInt("role") == common.RoleRootUser {
			return true, authz.ClearUserAuthorizationInTx(tx, userID)
		}
		return false, nil
	}
	if c.GetInt("role") != common.RoleRootUser {
		return false, fmt.Errorf("only root can update admin permissions")
	}
	if userRole < common.RoleAdminUser {
		return true, authz.ClearUserAuthorizationInTx(tx, userID)
	}
	return true, authz.SetUserPermissionsInTx(tx, userID, permissions)
}

type ManageRequest struct {
	Id     int    `json:"id"`
	Action string `json:"action"`
	Value  int    `json:"value"`
	Mode   string `json:"mode"`
}

// ManageUser Only admin user can do this
func ManageUser(c *gin.Context) {
	var req ManageRequest
	err := common.DecodeJson(c.Request.Body, &req)

	if err != nil {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	if req.Action == "add_quota" {
		// Adding, subtracting or overriding quota is a recharge.
		if !authz.Can(c.GetInt("id"), c.GetInt("role"), authz.BillingWrite) {
			common.ApiErrorStatus(c, http.StatusForbidden, common.NewMessage("Unauthorized, insufficient privileges"))
			return
		}
		manageUserQuota(c, req)
		return
	}
	user := model.User{
		Id: req.Id,
	}
	// Fill attributes
	model.DB.Unscoped().Where(&user).First(&user)
	if user.Id == 0 {
		common.ApiErrorT(c, "User does not exist")
		return
	}
	myRole := c.GetInt("role")
	if !canManageTargetRole(myRole, user.Role) {
		common.ApiErrorT(c, "No permission to update users of same or higher permission level")
		return
	}
	switch req.Action {
	case "disable":
		if user.Role == common.RoleRootUser {
			common.ApiErrorT(c, "Cannot disable super administrator user")
			return
		}
	case "enable":
	case "delete":
		if user.Role == common.RoleRootUser {
			common.ApiErrorT(c, "Cannot delete super administrator account")
			return
		}
		authorization := requireAdminUserProof(c, service.VerificationScopeAdminUserDelete, service.AdminUserContext{UserID: user.Id})
		if authorization == nil {
			return
		}
		revokedAccessTokens, err := user.Delete()
		if err != nil {
			common.ApiError(c, err)
			return
		}
		// 删除用户后，强制清理 Redis 中所有该用户令牌的缓存，
		// 避免已缓存的令牌在 TTL 过期前仍能通过 TokenAuth 校验。
		if err := model.InvalidateUserTokensCache(user.Id); err != nil {
			common.SysLog(common.LogText("failed to invalidate tokens cache for user %d: %s", user.Id, err.Error()))
		}
		recordManageAuditFor(c, user.Id, "user.manage", map[string]any{
			"action":                req.Action,
			"username":              user.Username,
			"id":                    user.Id,
			"verification_method":   authorization.Method,
			"revoked_access_tokens": revokedAccessTokens,
		})
		c.JSON(http.StatusOK, gin.H{
			"success": true,
			"message": "",
		})
		return
	case "promote":
		if myRole != common.RoleRootUser {
			common.ApiErrorT(c, "Regular administrators cannot promote other users to administrator")
			return
		}
		if user.Role >= common.RoleAdminUser {
			common.ApiErrorT(c, "This user is already an administrator")
			return
		}
		user.Role = common.RoleAdminUser
	case "demote":
		if user.Role == common.RoleRootUser {
			common.ApiErrorT(c, "Cannot demote super administrator user")
			return
		}
		if user.Role == common.RoleCommonUser {
			common.ApiErrorT(c, "This user is already a common user")
			return
		}
		user.Role = common.RoleCommonUser
	case "set_deputy", "set_admin":
		// Converting between full and deputy admin is root's, like promote.
		if myRole != common.RoleRootUser {
			common.ApiErrorT(c, "Regular administrators cannot promote other users to administrator")
			return
		}
		if req.Action == "set_deputy" && user.Role == common.RoleRootUser {
			common.ApiErrorT(c, "Cannot demote super administrator user")
			return
		}
		deputy, err := authz.IsDeputy(user.Id)
		if err != nil {
			common.ApiError(c, err)
			return
		}
		deputy = deputy && user.Role == common.RoleAdminUser
		if req.Action == "set_deputy" && deputy {
			common.ApiErrorT(c, "This user is already a deputy admin")
			return
		}
		if req.Action == "set_admin" && !deputy {
			common.ApiErrorT(c, "This user is not a deputy admin")
			return
		}
	case "unlock_login":
	default:
		common.ApiErrorT(c, "Invalid parameters")
		return
	}

	authorization := requireAdminUserProof(c, service.VerificationScopeAdminUserManage, service.AdminUserManageContext{UserID: user.Id, Action: req.Action})
	if authorization == nil {
		return
	}
	if req.Action == "unlock_login" {
		// Clears the login lock and failure counts of the account and its
		// names, its sign-in codes of the last day, and the reset email limit of
		// its address. The account row and its sessions are not touched.
		wasLocked := middleware.ClearLoginLockout(c.Request.Context(), user.Id, user.Username, user.Email)
		middleware.ClearLoginEmailLimit(c.Request.Context(), user.Id)
		if user.Email != "" {
			middleware.ClearPasswordResetEmailLimit(c.Request.Context(), model.NormalizeEmail(user.Email))
		}
		recordManageAuditFor(c, user.Id, "user.login_unlock", map[string]any{
			"username":            user.Username,
			"id":                  user.Id,
			"verification_method": authorization.Method,
			"was_locked":          wasLocked,
		})
		c.JSON(http.StatusOK, gin.H{
			"success": true,
			"message": "",
			"data":    model.User{Role: user.Role, Status: user.Status},
		})
		return
	}
	if req.Action == "enable" || req.Action == "disable" {
		if err := changeUserStatus(c, &user, req.Action, authorization.Method); err != nil {
			common.ApiError(c, err)
			return
		}
		markAuditLogged(c)
		c.JSON(http.StatusOK, gin.H{
			"success": true,
			"message": "",
			"data":    model.User{Role: user.Role, Status: user.Status},
		})
		return
	}
	// A privilege change: the role and the authorization rows commit
	// together, so no node ever sees the new role with stale rows. Promote
	// and demote drop every override and the deputy assignment, so a
	// promoted user starts from the full admin baseline even when a stale
	// assignment is left for the id. set_deputy on a common user drops them
	// the same way before assigning, so it starts from the deputy baseline;
	// on a full admin it keeps the non-recharge overrides root granted.
	// set_admin removes the assignment.
	if err := model.DB.Transaction(func(tx *gorm.DB) error {
		switch req.Action {
		case "set_deputy":
			if user.Role == common.RoleAdminUser {
				if err := authz.AssignDeputyInTx(tx, user.Id); err != nil {
					return err
				}
				_, err := model.IncrementUserAuthVersionWithTx(tx, user.Id)
				return err
			}
			if err := authz.ClearUserAuthorizationInTx(tx, user.Id); err != nil {
				return err
			}
			if err := authz.AssignDeputyInTx(tx, user.Id); err != nil {
				return err
			}
			user.Role = common.RoleAdminUser
			return user.UpdateWithTx(tx, false)
		case "set_admin":
			if err := authz.UnassignDeputyInTx(tx, user.Id); err != nil {
				return err
			}
			_, err := model.IncrementUserAuthVersionWithTx(tx, user.Id)
			return err
		default:
			if err := user.UpdateWithTx(tx, false); err != nil {
				return err
			}
			return authz.ClearUserAuthorizationInTx(tx, user.Id)
		}
	}); err != nil {
		common.ApiError(c, err)
		return
	}
	// The change has committed and the new auth version already refuses
	// the account's sessions everywhere; what follows refreshes caches and
	// ends those sessions. A failure is logged and the change is still
	// audited and reported (the deputy assignment is read from the
	// database on every decision, so a stale policy snapshot cannot widen
	// it).
	model.BumpSyncTopic(model.SyncTopicAuthz)
	if err := authz.ReloadPolicy(); err != nil {
		common.SysError(common.LogText("failed to reload authz policy: %s", err.Error()))
	}
	if err := model.PublishUserAuthCache(user.Id); err != nil {
		common.SysError(common.LogText("failed to publish the auth cache of user %d: %v", user.Id, err))
	}
	revokeReason := "admin_role_change"
	if req.Action == "demote" {
		revokeReason = "admin_demote"
	}
	if _, err := model.RevokeAllUserSessions(user.Id, revokeReason); err != nil {
		common.SysError(common.LogText("failed to revoke the sessions of user %d: %v", user.Id, err))
	}
	// The user hash is published and the browser sessions are revoked above.
	// Only PAT/relay token caches still need an explicit invalidation;
	// deleting the user hash here would discard the freshly published
	// auth-version floor.
	if err := model.InvalidateUserTokensCache(user.Id); err != nil {
		common.SysLog(common.LogText("failed to invalidate tokens cache for user %d: %s", user.Id, err.Error()))
	}
	recordManageAuditFor(c, user.Id, "user.manage", map[string]any{
		"action":              req.Action,
		"username":            user.Username,
		"id":                  user.Id,
		"verification_method": authorization.Method,
	})
	clearUser := model.User{
		Role:   user.Role,
		Status: user.Status,
	}
	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "",
		"data":    clearUser,
	})
	return
}

type topUpRequest struct {
	Key string `json:"key"`
}

var topUpLocks sync.Map
var topUpCreateLock sync.Mutex

type topUpLock struct {
	ch chan struct{}
}

func newTopUpLock() *topUpLock {
	return &topUpLock{ch: make(chan struct{}, 1)}
}

// Lock waits for the user's earlier request, or until this one is given up. A
// browser sends a request again when its connection breaks, and the second one
// must get the outcome of the first, not a refusal.
func (l *topUpLock) Lock(ctx context.Context) bool {
	select {
	case l.ch <- struct{}{}:
		return true
	case <-ctx.Done():
		return false
	}
}

func (l *topUpLock) Unlock() {
	select {
	case <-l.ch:
	default:
	}
}

func getTopUpLock(userID int) *topUpLock {
	if v, ok := topUpLocks.Load(userID); ok {
		return v.(*topUpLock)
	}
	topUpCreateLock.Lock()
	defer topUpCreateLock.Unlock()
	if v, ok := topUpLocks.Load(userID); ok {
		return v.(*topUpLock)
	}
	l := newTopUpLock()
	topUpLocks.Store(userID, l)
	return l
}

func TopUp(c *gin.Context) {
	if !operation_setting.IsPaymentComplianceConfirmed() {
		common.ApiErrorT(c, "Payment, redemption, subscription, and invitation reward features are disabled. The administrator must confirm compliance terms before enabling them.")
		return
	}

	id := c.GetInt("id")
	lock := getTopUpLock(id)
	if !lock.Lock(c.Request.Context()) {
		common.ApiErrorT(c, "Top-up is processing, please try again later")
		return
	}
	defer lock.Unlock()
	req := topUpRequest{}
	err := c.ShouldBindJSON(&req)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	quota, err := model.Redeem(req.Key, id)
	if errors.Is(err, model.ErrRedeemedBefore) {
		// Nothing was added now, so data stays what this call credited.
		c.JSON(http.StatusOK, gin.H{
			"success":          true,
			"message":          "",
			"data":             0,
			"already_redeemed": quota,
		})
		return
	}
	if err != nil {
		// 不向用户暴露兑换失败的细分原因，避免攻击者根据错误类型判断兑换码状态。
		common.ApiErrorT(c, "Redemption failed, please try again later")
		logger.LogError(c, common.LogText("failed to redeem key %s for user %d: %s", req.Key, id, err.Error()))
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "",
		"data":    quota,
	})
}

type UpdateUserSettingRequest struct {
	QuotaWarningType                 string  `json:"notify_type"`
	QuotaWarningThreshold            float64 `json:"quota_warning_threshold"`
	QuotaWarningEnabled              *bool   `json:"quota_warning_enabled,omitempty"`
	WebhookUrl                       string  `json:"webhook_url,omitempty"`
	WebhookSecret                    string  `json:"webhook_secret,omitempty"`
	NotificationEmail                string  `json:"notification_email,omitempty"`
	BarkUrl                          string  `json:"bark_url,omitempty"`
	GotifyUrl                        string  `json:"gotify_url,omitempty"`
	GotifyToken                      string  `json:"gotify_token,omitempty"`
	GotifyPriority                   int     `json:"gotify_priority,omitempty"`
	UpstreamModelUpdateNotifyEnabled *bool   `json:"upstream_model_update_notify_enabled,omitempty"`
	ChannelNotifyEnabled             *bool   `json:"channel_notify_enabled,omitempty"`
	AcceptUnsetModelRatioModel       bool    `json:"accept_unset_model_ratio_model"`
	RecordIpLog                      bool    `json:"record_ip_log"`
}

func UpdateUserSetting(c *gin.Context) {
	var req UpdateUserSettingRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}

	// 验证预警类型
	if req.QuotaWarningType != dto.NotifyTypeEmail && req.QuotaWarningType != dto.NotifyTypeWebhook && req.QuotaWarningType != dto.NotifyTypeBark && req.QuotaWarningType != dto.NotifyTypeGotify {
		common.ApiErrorT(c, "Invalid warning type")
		return
	}

	// 验证预警阈值，0 表示使用系统默认阈值
	if req.QuotaWarningThreshold < 0 {
		common.ApiErrorT(c, "Reminder threshold cannot be negative")
		return
	}

	// 如果是webhook类型,验证webhook地址
	if req.QuotaWarningType == dto.NotifyTypeWebhook {
		if req.WebhookUrl == "" {
			common.ApiErrorT(c, "Webhook URL cannot be empty")
			return
		}
		// 验证URL格式
		if _, err := url.ParseRequestURI(req.WebhookUrl); err != nil {
			common.ApiErrorT(c, "Invalid Webhook URL")
			return
		}
	}

	// 如果是邮件类型，验证邮箱地址
	if req.QuotaWarningType == dto.NotifyTypeEmail && req.NotificationEmail != "" {
		// 验证邮箱格式
		if !strings.Contains(req.NotificationEmail, "@") {
			common.ApiErrorT(c, "Invalid email address")
			return
		}
	}

	// 如果是Bark类型，验证Bark URL
	if req.QuotaWarningType == dto.NotifyTypeBark {
		if req.BarkUrl == "" {
			common.ApiErrorT(c, "Bark push URL cannot be empty")
			return
		}
		// 验证URL格式
		if _, err := url.ParseRequestURI(req.BarkUrl); err != nil {
			common.ApiErrorT(c, "Invalid Bark push URL")
			return
		}
		// 检查是否是HTTP或HTTPS
		if !strings.HasPrefix(req.BarkUrl, "https://") && !strings.HasPrefix(req.BarkUrl, "http://") {
			common.ApiErrorT(c, "URL must start with http:// or https://")
			return
		}
	}

	// 如果是Gotify类型，验证Gotify URL和Token
	if req.QuotaWarningType == dto.NotifyTypeGotify {
		if req.GotifyUrl == "" {
			common.ApiErrorT(c, "Gotify server URL cannot be empty")
			return
		}
		if req.GotifyToken == "" {
			common.ApiErrorT(c, "Gotify token cannot be empty")
			return
		}
		// 验证URL格式
		if _, err := url.ParseRequestURI(req.GotifyUrl); err != nil {
			common.ApiErrorT(c, "Invalid Gotify server URL")
			return
		}
		// 检查是否是HTTP或HTTPS
		if !strings.HasPrefix(req.GotifyUrl, "https://") && !strings.HasPrefix(req.GotifyUrl, "http://") {
			common.ApiErrorT(c, "URL must start with http:// or https://")
			return
		}
	}

	userId := c.GetInt("id")
	user, err := model.GetUserById(userId, true)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	// 从已保存的设置出发，语言、侧边栏、扣费策略等不由此表单管理的字段保持不变；
	// 请求未携带的开关也保持原值
	settings := user.GetSetting()
	settings.NotifyType = req.QuotaWarningType
	settings.QuotaWarningThreshold = req.QuotaWarningThreshold
	settings.AcceptUnsetRatioModel = req.AcceptUnsetModelRatioModel
	settings.RecordIpLog = req.RecordIpLog
	if req.QuotaWarningEnabled != nil {
		settings.QuotaWarningEnabled = req.QuotaWarningEnabled
	}
	if user.Role >= common.RoleAdminUser {
		if req.UpstreamModelUpdateNotifyEnabled != nil {
			settings.UpstreamModelUpdateNotifyEnabled = *req.UpstreamModelUpdateNotifyEnabled
		}
		if req.ChannelNotifyEnabled != nil {
			settings.ChannelNotifyEnabled = req.ChannelNotifyEnabled
		}
	}

	// 只保留所选通知方式的配置，其他方式的配置清空
	settings.WebhookUrl, settings.WebhookSecret = "", ""
	settings.NotificationEmail = ""
	settings.BarkUrl = ""
	settings.GotifyUrl, settings.GotifyToken, settings.GotifyPriority = "", "", 0
	switch req.QuotaWarningType {
	case dto.NotifyTypeWebhook:
		settings.WebhookUrl = req.WebhookUrl
		settings.WebhookSecret = req.WebhookSecret
	case dto.NotifyTypeEmail:
		settings.NotificationEmail = req.NotificationEmail
	case dto.NotifyTypeBark:
		settings.BarkUrl = req.BarkUrl
	case dto.NotifyTypeGotify:
		settings.GotifyUrl = req.GotifyUrl
		settings.GotifyToken = req.GotifyToken
		// Gotify优先级范围0-10，超出范围则使用默认值5
		if req.GotifyPriority < 0 || req.GotifyPriority > 10 {
			settings.GotifyPriority = 5
		} else {
			settings.GotifyPriority = req.GotifyPriority
		}
	}

	// 更新用户设置
	if err := model.UpdateUserSetting(user.Id, settings); err != nil {
		common.ApiErrorT(c, "Update failed")
		return
	}

	common.ApiSuccessT(c, "Settings updated", nil)
}
