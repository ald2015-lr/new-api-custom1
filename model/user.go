package model

import (
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/setting/operation_setting"

	"github.com/bytedance/gopkg/util/gopool"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const UserNameMaxLength = 20

var userSortColumns = map[string]string{
	"id":            "id",
	"username":      "username",
	"quota":         "quota",
	"group":         "group",
	"created_at":    "created_at",
	"last_login_at": "last_login_at",
}

// UserSortByInviteCount sorts users by how many users they invited (users
// whose inviter_id is the user, deleted ones included; see countedInvitees).
const UserSortByInviteCount = "invite_count"

type UserSortOptions struct {
	SortBy    string
	SortOrder string
}

func NewUserSortOptions(sortBy string, sortOrder string) UserSortOptions {
	normalizedSortBy := strings.ToLower(strings.TrimSpace(sortBy))
	normalizedSortOrder := strings.ToLower(strings.TrimSpace(sortOrder))
	if _, ok := userSortColumns[normalizedSortBy]; !ok && normalizedSortBy != UserSortByInviteCount {
		normalizedSortBy = "id"
		normalizedSortOrder = "desc"
	} else if normalizedSortOrder != "asc" {
		normalizedSortOrder = "desc"
	}

	return UserSortOptions{
		SortBy:    normalizedSortBy,
		SortOrder: normalizedSortOrder,
	}
}

func (options UserSortOptions) Apply(query *gorm.DB) *gorm.DB {
	if options.SortBy == UserSortByInviteCount {
		// One grouped scan of the inviter_id index joined to the page query.
		// Users who invited nobody have no row there; COALESCE turns them into
		// 0 so NULL ordering, which differs between databases, never applies.
		// The id tie-breaker shares the expression: a later Order call would
		// replace an expression ORDER BY. The derived columns have their own
		// names so the page query's unqualified conditions stay unambiguous.
		userId := clause.Column{Table: clause.CurrentTable, Name: "id"}
		inviteCounts := countedInvitees(query.Session(&gorm.Session{NewDB: true})).
			Select("inviter_id AS invite_user_id, COUNT(*) AS invite_count").
			Group("inviter_id")
		direction := "DESC"
		if options.SortOrder == "asc" {
			direction = "ASC"
		}
		return query.
			Joins("LEFT JOIN (?) AS user_invite_counts ON user_invite_counts.invite_user_id = ?", inviteCounts, userId).
			Order(clause.OrderBy{Expression: clause.Expr{
				SQL:                "COALESCE(user_invite_counts.invite_count, 0) " + direction + ", ? DESC",
				Vars:               []any{userId},
				WithoutParentheses: true,
			}})
	}
	columnName, ok := userSortColumns[options.SortBy]
	if !ok {
		columnName = "id"
	}
	q := query.Order(clause.OrderByColumn{
		Column: clause.Column{Name: columnName},
		Desc:   options.SortOrder != "asc",
	})
	if columnName != "id" {
		q = q.Order(clause.OrderByColumn{
			Column: clause.Column{Name: "id"},
			Desc:   true,
		})
	}
	return q
}

func resolveUserSortOptions(sortOptions []UserSortOptions) UserSortOptions {
	if len(sortOptions) == 0 {
		return NewUserSortOptions("", "")
	}
	return sortOptions[0]
}

// User if you add sensitive fields, don't forget to clean them in setupLogin function.
// Otherwise, the sensitive information will be saved on local storage in plain text!
type User struct {
	Id                   int                        `json:"id"`
	Username             string                     `json:"username" gorm:"unique;index" validate:"max=20"`
	Password             string                     `json:"password" gorm:"not null;" validate:"min=8,max=128"`
	HasPassword          bool                       `json:"-" gorm:"-:all"`
	OriginalPassword     string                     `json:"original_password" gorm:"-:all"` // this field is only for Password change verification, don't save it to database!
	DisplayName          string                     `json:"display_name" gorm:"index" validate:"max=20"`
	Role                 int                        `json:"role" gorm:"type:int;default:1"`   // admin, common
	Status               int                        `json:"status" gorm:"type:int;default:1"` // enabled, disabled
	Email                string                     `json:"email" gorm:"index" validate:"max=50"`
	GitHubId             string                     `json:"github_id" gorm:"column:github_id;index"`
	DiscordId            string                     `json:"discord_id" gorm:"column:discord_id;index"`
	OidcId               string                     `json:"oidc_id" gorm:"column:oidc_id;index"`
	WeChatId             string                     `json:"wechat_id" gorm:"column:wechat_id;index"`
	TelegramId           string                     `json:"telegram_id" gorm:"column:telegram_id;index"`
	VerificationCode     string                     `json:"verification_code" gorm:"-:all"`                         // this field is only for Email verification, don't save it to database!
	AccessToken          *string                    `json:"-" gorm:"type:char(32);column:access_token;uniqueIndex"` // Deprecated: 旧版面板访问令牌，仅在升级后的过渡期内使用；删除 users.access_token 列时一并移除。
	AccessTokenCreatedAt *int64                     `json:"-" gorm:"type:bigint;column:access_token_created_at"`    // Deprecated: 旧版面板访问令牌，仅在升级后的过渡期内使用；删除 users.access_token 列时一并移除。
	Quota                int                        `json:"quota" gorm:"type:int;default:0"`
	UsedQuota            int                        `json:"used_quota" gorm:"type:int;default:0;column:used_quota"` // used quota
	RequestCount         int                        `json:"request_count" gorm:"type:int;default:0;"`               // request number
	Group                string                     `json:"group" gorm:"type:varchar(64);default:'default'"`
	AffCode              string                     `json:"aff_code" gorm:"type:varchar(32);column:aff_code;uniqueIndex"`
	AffCount             int                        `json:"aff_count" gorm:"type:int;default:0;column:aff_count"`
	AffQuota             int                        `json:"aff_quota" gorm:"type:int;default:0;column:aff_quota"`           // 邀请剩余额度
	AffHistoryQuota      int                        `json:"aff_history_quota" gorm:"type:int;default:0;column:aff_history"` // 邀请历史额度
	InviterId            int                        `json:"inviter_id" gorm:"type:int;column:inviter_id;index"`
	DeletedAt            gorm.DeletedAt             `gorm:"index"`
	LinuxDOId            string                     `json:"linux_do_id" gorm:"column:linux_do_id;index"`
	Setting              string                     `json:"setting" gorm:"type:text;column:setting"`
	Remark               string                     `json:"remark,omitempty" gorm:"type:varchar(255)" validate:"max=255"`
	StripeCustomer       string                     `json:"stripe_customer" gorm:"type:varchar(64);column:stripe_customer;index"`
	CreatedAt            int64                      `json:"created_at" gorm:"autoCreateTime;column:created_at"`
	LastLoginAt          int64                      `json:"last_login_at" gorm:"default:0;column:last_login_at"`
	AuthVersion          int64                      `json:"-" gorm:"type:bigint;not null;default:1;column:auth_version"`
	WalletSpentQuota     int64                      `json:"-" gorm:"type:bigint;not null;default:0;column:wallet_spent_quota"` // W: net quota debited from the wallet for usage (expiring bonuses are consumed first)
	WalletUsedAt         int64                      `json:"-" gorm:"type:bigint;not null;default:0;column:wallet_used_at"`     // unix second of the last wallet usage debit
	BonusSpentCursor     int64                      `json:"-" gorm:"type:bigint;not null;default:0;column:bonus_spent_cursor"` // part of W already attributed to bonus grants
	BonusSettledAt       int64                      `json:"-" gorm:"type:bigint;not null;default:0;column:bonus_settled_at"`   // unix second of the last bonus settlement
	BonusSettledFrom     int64                      `json:"-" gorm:"type:bigint;not null;default:0;column:bonus_settled_from"` // start of the last settlement's window (the settlement before it)
	BonusSettledPaid     int64                      `json:"-" gorm:"type:bigint;not null;default:0;column:bonus_settled_paid"` // paid part of the last settlement not yet matched by a refund
	AdminPermissions     map[string]map[string]bool `json:"admin_permissions,omitempty" gorm:"-:all"`
	InviteCount          int64                      `json:"invite_count,omitempty" gorm:"-:all"`     // admin list only: invited users, deleted ones included
	InviteAbuseBan       string                     `json:"invite_abuse_ban,omitempty" gorm:"-:all"` // admin list only: kind of the active invite abuse ban
	LinkedBanCount       int64                      `json:"linked_ban_count,omitempty" gorm:"-:all"` // admin list only: accounts still disabled that the invite abuse rule disabled together with this one (LinkedInviteAbuseUserIds)
	AdminRole            string                     `json:"admin_role,omitempty" gorm:"-:all"`       // role-10 users in admin views: admin or deputy; on create, the requested kind

	// AccessRestrictions is the stored UserAccessRestrictions JSON ("" or NULL
	// for none); only UpdateUserAccessRestrictionsWithTx writes it.
	// AccessRestrictionsView carries the parsed value in admin views, and
	// PUT /api/user/ replaces the stored value when the request has it.
	AccessRestrictions     string                  `json:"-" gorm:"type:text;column:access_restrictions"`
	AccessRestrictionsView *UserAccessRestrictions `json:"access_restrictions,omitempty" gorm:"-:all"`
}

func (user *User) ToBaseUser() *UserBase {
	cache := &UserBase{
		Id:          user.Id,
		Group:       user.Group,
		Quota:       user.Quota,
		Status:      user.Status,
		Role:        user.Role,
		Username:    user.Username,
		Setting:     user.Setting,
		Email:       user.Email,
		AuthVersion: user.AuthVersion,
		CacheSchema: userCacheSchemaVersion,

		AccessRestrictions: user.AccessRestrictions,
	}
	return cache
}

// Deprecated: 旧版面板访问令牌，仅在升级后的过渡期内使用；删除 users.access_token 列时一并移除。
func (user *User) GetAccessToken() string {
	if user.AccessToken == nil {
		return ""
	}
	return *user.AccessToken
}

// Deprecated: 旧版面板访问令牌，仅在升级后的过渡期内使用；删除 users.access_token 列时一并移除。
func (user *User) SetAccessToken(token string) {
	user.AccessToken = &token
}

// RevokeUserAccessToken returns the generation actually revoked under the row lock.
//
// Deprecated: 旧版面板访问令牌，仅在升级后的过渡期内使用；删除 users.access_token 列时一并移除。
func RevokeUserAccessToken(id int) (string, error) {
	var tokenRef string
	err := DB.Transaction(func(tx *gorm.DB) error {
		var user User
		if err := lockForUpdate(tx).Select("id", "access_token").First(&user, id).Error; err != nil {
			return err
		}
		tokenRef = AccessTokenFingerprint(user.GetAccessToken())
		if tokenRef == "" {
			return nil
		}
		return tx.Model(&User{}).Where("id = ?", id).Updates(map[string]any{"access_token": nil, "access_token_created_at": nil}).Error
	})
	return tokenRef, err
}

func (user *User) GetSetting() dto.UserSetting {
	setting := dto.UserSetting{}
	if user.Setting != "" {
		err := common.Unmarshal([]byte(user.Setting), &setting)
		if err != nil {
			common.SysLog(common.LogText("failed to unmarshal setting: %s", err.Error()))
		}
	}
	return setting
}

func (user *User) SetSetting(setting dto.UserSetting) {
	settingBytes, err := common.Marshal(setting)
	if err != nil {
		common.SysLog(common.LogText("failed to marshal setting: %s", err.Error()))
		return
	}
	user.Setting = string(settingBytes)
}

func UpdateUserSetting(userId int, setting dto.UserSetting) error {
	if userId == 0 {
		return common.NewMessage("ID is empty!")
	}
	settingBytes, err := common.Marshal(setting)
	if err != nil {
		return err
	}
	settingValue := string(settingBytes)
	if err = DB.Model(&User{}).Where("id = ?", userId).Update("setting", settingValue).Error; err != nil {
		return err
	}
	return PublishUserAuthCache(userId)
}

// userBindColumns 允许通过 UpdateUserBindColumn 更新的第三方账号绑定列白名单。
// 列名只可能来自代码内部的 provider 实现，白名单是防御纵深，不依赖调用方自律。
var userBindColumns = map[string]bool{
	"github_id":   true,
	"discord_id":  true,
	"oidc_id":     true,
	"linux_do_id": true,
	"wechat_id":   true,
}

// UpdateUserBindColumn 第三方账号绑定字段的专用更新。
// 绑定操作必须只写绑定列：若改为“读取完整用户 → 改一个字段 → 整体更新”，
// 读快照期间并发发生的封禁、降权或分组变更会被旧快照覆盖恢复。
// 角色、状态、分组只允许通过各自带锁/CAS 的专用方法修改。
func UpdateUserBindColumn(userId int, column string, value string) error {
	if userId <= 0 {
		return common.NewMessage("ID is empty!")
	}
	if !userBindColumns[column] {
		return fmt.Errorf("invalid user bind column: %s", column)
	}
	return DB.Model(&User{}).Where("id = ?", userId).Update(column, value).Error
}

// 根据用户角色生成默认的边栏配置
func generateDefaultSidebarConfigForRole(userRole int) string {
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

// CheckUserExistOrDeleted check if user exist or deleted, if not exist, return false, nil, if deleted or exist, return true, nil
func CheckUserExistOrDeleted(username string, email string) (bool, error) {
	var user User

	// err := DB.Unscoped().First(&user, "username = ? or email = ?", username, email).Error
	// check email if empty
	var err error
	email = NormalizeEmail(email)
	if email == "" {
		err = DB.Unscoped().First(&user, "username = ?", username).Error
	} else {
		err = DB.Unscoped().First(&user, "username = ? or LOWER(email) = ?", username, email).Error
	}
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			// not exist, return false, nil
			return false, nil
		}
		// other error, return false, err
		return false, err
	}
	// exist, return true, nil
	return true, nil
}

func NormalizeEmail(email string) string {
	return strings.ToLower(strings.TrimSpace(email))
}

func emailQuery(tx *gorm.DB, email string) *gorm.DB {
	if tx == nil {
		tx = DB
	}
	return tx.Unscoped().Model(&User{}).Where("LOWER(email) = ?", NormalizeEmail(email))
}

func CountUsersByEmail(email string) (int64, error) {
	email = NormalizeEmail(email)
	if email == "" {
		return 0, nil
	}
	var count int64
	err := emailQuery(DB, email).Count(&count).Error
	return count, err
}

func IsEmailAvailable(email string, excludeUserID int) (bool, error) {
	email = NormalizeEmail(email)
	if email == "" {
		return true, nil
	}
	query := emailQuery(DB, email)
	if excludeUserID > 0 {
		query = query.Where("id <> ?", excludeUserID)
	}
	var count int64
	if err := query.Count(&count).Error; err != nil {
		return false, err
	}
	return count == 0, nil
}

func EnsureEmailAvailable(email string, excludeUserID int) error {
	available, err := IsEmailAvailable(email, excludeUserID)
	if err != nil {
		return err
	}
	if !available {
		return ErrEmailAlreadyTaken
	}
	return nil
}

// withNormalizedEmailLock serializes concurrent writers that target the same
// normalized email inside tx, so a "check then write" sequence cannot be raced
// by two transactions. It must be called inside an active transaction; the lock
// is scoped to that transaction and released on commit/rollback.
//
//   - PostgreSQL: transaction-level advisory lock keyed by the normalized email.
//   - MySQL (default REPEATABLE READ): a locking read that takes a next-key/gap
//     lock on the email index, blocking concurrent inserts of the same value.
//   - SQLite: no explicit lock; the single-writer model already serializes the
//     write, so a racing second write fails instead of duplicating.
//
// An empty email is allowed to repeat and needs no serialization.
func withNormalizedEmailLock(tx *gorm.DB, email string, fn func(tx *gorm.DB) error) error {
	if err := lockNormalizedEmail(tx, email); err != nil {
		return err
	}
	return fn(tx)
}

func lockNormalizedEmail(tx *gorm.DB, email string) error {
	email = NormalizeEmail(email)
	if email == "" {
		return nil
	}
	switch {
	case common.UsingMainDatabase(common.DatabaseTypePostgreSQL):
		if err := tx.Exec("SELECT pg_advisory_xact_lock(hashtext(?))", email).Error; err != nil {
			return err
		}
	case common.UsingMainDatabase(common.DatabaseTypeMySQL):
		var ids []int
		if err := tx.Raw("SELECT id FROM users WHERE email = ? FOR UPDATE", email).Scan(&ids).Error; err != nil {
			return err
		}
	}
	return nil
}

func GetMaxUserId() int {
	var user User
	DB.Unscoped().Last(&user)
	return user.Id
}

func GetAllUsers(pageInfo *common.PageInfo, sortOptions ...UserSortOptions) (users []*User, total int64, err error) {
	// Get total count
	err = DB.Unscoped().Model(&User{}).Count(&total).Error
	if err != nil {
		return nil, 0, err
	}

	// Get paginated users
	order := resolveUserSortOptions(sortOptions)
	err = order.Apply(DB.Unscoped()).Limit(pageInfo.GetPageSize()).Offset(pageInfo.GetStartIdx()).Omit("password", "access_token").Find(&users).Error
	if err != nil {
		return nil, 0, err
	}
	if err = fillUserInviteInfo(DB, users); err != nil {
		return nil, 0, err
	}

	return users, total, nil
}

// fillUserInviteInfo sets InviteCount, InviteAbuseBan and LinkedBanCount on a
// listed page with one query each; the page holds at most 100 users.
func fillUserInviteInfo(tx *gorm.DB, users []*User) error {
	if len(users) == 0 {
		return nil
	}
	ids := make([]int, 0, len(users))
	for _, user := range users {
		ids = append(ids, user.Id)
	}
	var counts []struct {
		InviterId   int
		InviteCount int64
	}
	if err := countedInvitees(tx).Select("inviter_id, COUNT(*) AS invite_count").
		Where("inviter_id IN ?", ids).Group("inviter_id").Scan(&counts).Error; err != nil {
		return err
	}
	var bans []InviteAbuseBan
	if err := tx.Select("user_id", "inviter_id", "kind", "released_at").Where("user_id IN ?", ids).Find(&bans).Error; err != nil {
		return err
	}
	inviterIds := slices.Clone(ids)
	for _, ban := range bans {
		inviterIds = append(inviterIds, ban.InviterId)
	}
	var disabled []struct {
		InviterId int
		Accounts  int64
	}
	if err := disabledInviteAbuseBans(tx).Select("inviter_id, COUNT(*) AS accounts").
		Where("inviter_id IN ?", inviterIds).Group("inviter_id").Scan(&disabled).Error; err != nil {
		return err
	}
	// The inviters disabled as invited users of someone else: their records are
	// not among those of the group that names them.
	var elsewhere []InviteAbuseBan
	if len(inviterIds) > len(ids) {
		if err := disabledInviteAbuseBans(tx).Select("user_id", "inviter_id").
			Where("user_id IN ? AND inviter_id <> user_id", inviterIds[len(ids):]).Find(&elsewhere).Error; err != nil {
			return err
		}
	}
	disabledElsewhere := make(map[int]int, len(elsewhere))
	for _, ban := range elsewhere {
		disabledElsewhere[ban.UserId] = ban.InviterId
	}
	disabledTogether := make(map[int]int64, len(disabled))
	for _, group := range disabled {
		disabledTogether[group.InviterId] = group.Accounts
	}
	inviteCounts := make(map[int]int64, len(counts))
	for _, count := range counts {
		inviteCounts[count.InviterId] = count.InviteCount
	}
	userBans := make(map[int]InviteAbuseBan, len(bans))
	for _, ban := range bans {
		userBans[ban.UserId] = ban
	}
	for _, user := range users {
		ban, recorded := userBans[user.Id]
		user.InviteCount, user.LinkedBanCount = inviteCounts[user.Id], disabledTogether[user.Id]
		if recorded && ban.InviterId != user.Id {
			user.LinkedBanCount += disabledTogether[ban.InviterId]
			if by, ok := disabledElsewhere[ban.InviterId]; ok && by != user.Id {
				user.LinkedBanCount++
			}
		}
		if !recorded || ban.ReleasedAt != 0 {
			continue
		}
		user.InviteAbuseBan = ban.Kind
		if user.Status == common.UserStatusDisabled && !user.DeletedAt.Valid {
			user.LinkedBanCount-- // the user itself is in its group
		}
	}
	return nil
}

// UserIDScope restricts a user search by id: Only, when not nil, keeps just
// these ids (an empty Only matches nobody); Except drops these ids.
type UserIDScope struct {
	Only   []int
	Except []int
}

func SearchUsers(keyword string, group string, role *int, status *int, inviterId *int, idScope UserIDScope, startIdx int, num int, sortOptions ...UserSortOptions) ([]*User, int64, error) {
	var users []*User
	var total int64
	var err error

	// 构建基础查询
	query := DB.Unscoped().Model(&User{})
	if inviterId != nil {
		// Exactly the users the inviter's invite_count counts.
		query = countedInvitees(DB).Where("inviter_id = ?", *inviterId)
	}

	// 构建搜索条件
	likeCondition := "username LIKE ? OR email LIKE ? OR display_name LIKE ?"
	likeArgs := []any{"%" + keyword + "%", "%" + keyword + "%", "%" + keyword + "%"}

	// 尝试将关键字转换为整数ID
	keywordInt, err := strconv.Atoi(keyword)
	if err == nil {
		// 如果是数字，同时搜索ID和其他字段
		likeCondition = "id = ? OR " + likeCondition
		likeArgs = append([]any{keywordInt}, likeArgs...)
	}

	query = query.Where("("+likeCondition+")", likeArgs...)
	if group != "" {
		query = query.Where(commonGroupCol+" = ?", group)
	}
	if role != nil {
		query = query.Where("role = ?", *role)
	}
	if idScope.Only != nil {
		query = query.Where("id IN ?", idScope.Only)
	}
	// GORM renders an empty NOT IN list as NOT IN (NULL), which matches nothing.
	if len(idScope.Except) > 0 {
		query = query.Where("id NOT IN ?", idScope.Except)
	}
	if status != nil {
		if *status == -1 {
			query = query.Where("deleted_at IS NOT NULL")
		} else {
			query = query.Where("deleted_at IS NULL").Where("status = ?", *status)
		}
	}

	// 获取总数
	err = query.Count(&total).Error
	if err != nil {
		return nil, 0, err
	}

	// 获取分页数据
	order := resolveUserSortOptions(sortOptions)
	err = order.Apply(query.Omit("password", "access_token")).Limit(num).Offset(startIdx).Find(&users).Error
	if err != nil {
		return nil, 0, err
	}
	if err = fillUserInviteInfo(DB, users); err != nil {
		return nil, 0, err
	}

	return users, total, nil
}

func GetUserById(id int, selectAll bool) (*User, error) {
	if id == 0 {
		return nil, common.NewMessage("ID is empty!")
	}
	user := User{Id: id}
	var err error = nil
	if selectAll {
		err = DB.First(&user, "id = ?", id).Error
	} else {
		err = DB.Omit("password", "access_token").First(&user, "id = ?", id).Error
	}
	return &user, err
}

// GetSelfUserById reads dashboard profile data and password existence in one
// query. The password hash and management access token are never selected.
func GetSelfUserById(id int) (*User, error) {
	if id == 0 {
		return nil, common.NewMessage("ID is empty!")
	}
	var profile struct {
		User
		HasPassword bool `gorm:"column:has_password"`
	}
	err := DB.Model(&User{}).Select([]string{
		"id", "username", "display_name", "role", "status", "email",
		"github_id", "discord_id", "oidc_id", "wechat_id", "telegram_id",
		"group", "quota", "used_quota", "request_count", "aff_code", "aff_count",
		"aff_quota", "aff_history", "inviter_id", "linux_do_id", "setting",
		"stripe_customer", "auth_version",
		"CASE WHEN password <> '' THEN 1 ELSE 0 END AS has_password",
	}).First(&profile, "id = ?", id).Error
	profile.User.HasPassword = profile.HasPassword
	return &profile.User, err
}

// GetUserIdByAffCode resolves the invite code a sign-up carries to the
// inviter's id. Only an enabled account that is not deleted can invite: the
// code of a disabled or deleted user is not found, so the new account gets
// no inviter, no invite reward and no invite abuse check.
func GetUserIdByAffCode(affCode string) (int, error) {
	if affCode == "" {
		return 0, errors.New("affiliate code is empty")
	}
	var user User
	err := DB.Select("id").Where("status = ?", common.UserStatusEnabled).First(&user, "aff_code = ?", affCode).Error
	return user.Id, err
}

// DeleteUserById soft-deletes a user and returns how many scoped access tokens
// were deleted with it.
func DeleteUserById(id int) (int64, error) {
	if id == 0 {
		return 0, common.NewMessage("ID is empty!")
	}
	user := User{Id: id}
	return user.Delete()
}

// HardDeleteUserById permanently deletes a user and returns how many scoped
// access tokens were deleted with it.
func HardDeleteUserById(id int) (int64, error) {
	if id == 0 {
		return 0, common.NewMessage("ID is empty!")
	}
	user := User{Id: id}
	return user.HardDelete(nil)
}

// TransferAffQuotaToQuota moves invitation balance into the wallet. Expiring
// invite rewards are transferred first (earliest expiry first), then legacy
// invitation balance; the transferred amount becomes ordinary wallet quota
// that never expires and is not usage. A transfer is at least one unit
// (QuotaPerUnit), or the whole invitation balance, so a balance below the
// minimum, such as a single expiring invite reward, can still be moved.
func (user *User) TransferAffQuotaToQuota(quota int) error {
	minimumText := logger.FormatQuota(common.QuotaFromFloat(common.QuotaPerUnit))
	if quota <= 0 {
		return common.NewMessage("Minimum transfer quota is {{min}}!", map[string]any{"min": minimumText})
	}
	belowMinimum := float64(quota) < common.QuotaPerUnit

	var affAfter, quotaAfter int64
	err := DB.Transaction(func(tx *gorm.DB) error {
		// 加锁查询用户以确保数据一致性
		acct, err := lockBonusAccount(tx, user.Id)
		if err != nil {
			return err
		}
		if acct.DeletedAt.Valid {
			return gorm.ErrRecordNotFound
		}
		// 再次检查用户的AffQuota是否足够
		if acct.AffQuota < int64(quota) {
			return common.NewMessage("Invitation quota is insufficient!")
		}
		// Below the minimum only the whole balance may move; read under the
		// row lock, so it cannot change before the UPDATE.
		if belowMinimum && acct.AffQuota != int64(quota) {
			if float64(acct.AffQuota) >= common.QuotaPerUnit {
				return common.NewMessage("Minimum transfer quota is {{min}}!", map[string]any{"min": minimumText})
			}
			return common.NewMessage("An invitation balance below {{min}} can only be transferred in full ({{balance}})!", map[string]any{
				"min":     minimumText,
				"balance": logger.FormatQuota(int(acct.AffQuota)),
			})
		}
		if err := consumeAffBonusTx(tx, user.Id, int64(quota), common.GetTimestamp()); err != nil {
			return err
		}
		// Unscoped like every write under lockBonusAccount: the row is locked
		// and checked above, and a soft-delete scope would make MySQL lock the
		// deleted_at index after the primary key, the reverse of the order a
		// plain scoped UPDATE of the same user takes.
		result := tx.Unscoped().Model(&User{}).
			Where("id = ? AND aff_quota >= ? AND quota <= ?", user.Id, quota, common.MaxWalletQuota-quota).
			Updates(map[string]any{
				"aff_quota": gorm.Expr("aff_quota - ?", quota),
				"quota":     gorm.Expr("quota + ?", quota),
			})
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return ErrWalletQuotaLimitExceeded
		}
		affAfter = acct.AffQuota - int64(quota)
		quotaAfter = acct.Quota + int64(quota)
		return nil
	})
	if err != nil {
		return err
	}
	user.AffQuota = int(affAfter)
	user.Quota = int(quotaAfter)
	if err := cacheIncrUserQuota(user.Id, int64(quota)); err != nil {
		common.SysLog(common.LogText("failed to sync invitation quota transfer to user quota cache: %s", err.Error()))
	}
	return nil
}

func (user *User) prepareForInsert(tx *gorm.DB) error {
	user.Email = NormalizeEmail(user.Email)
	if err := ensureEmailAvailableWithTx(tx, user.Email, 0); err != nil {
		return err
	}
	if user.Password == "" {
		return nil
	}
	var err error
	user.Password, err = common.HashAccountPassword(user.Password)
	return err
}

// BindEmailToUser atomically checks email availability and assigns it to the
// user, serializing concurrent binds of the same email so two accounts cannot
// end up sharing one address. The email is normalized before check and store.
func BindEmailToUser(user *User, email string) error {
	email = NormalizeEmail(email)
	if err := DB.Transaction(func(tx *gorm.DB) error {
		return withNormalizedEmailLock(tx, email, func(tx *gorm.DB) error {
			if err := ensureEmailAvailableWithTx(tx, email, user.Id); err != nil {
				return err
			}
			user.Email = email
			return user.UpdateWithTx(tx, false)
		})
	}); err != nil {
		return err
	}
	return updateUserCache(*user)
}

// ReplaceUserEmail stores the address an administrator chose for an account,
// or none for an empty one, and returns the address it had. It takes the lock
// of BindEmailToUser and the account's row, and runs again after a deadlock:
// of two accounts given one address at the same time, one gets
// ErrEmailAlreadyTaken. The address the account already has changes nothing.
//
// The old address is worth nothing afterwards: a password reset link works
// only while the account has the address it was sent to, and an email binding
// only while the account has the one it was started with.
func ReplaceUserEmail(userId int, email string) (previous string, err error) {
	email = NormalizeEmail(email)
	err = repeatTransaction(func(tx *gorm.DB) error {
		if err := lockNormalizedEmail(tx, email); err != nil {
			return err
		}
		var user User
		if err := lockForUpdate(tx).Select("id", "email").First(&user, userId).Error; err != nil {
			return err
		}
		previous = strings.TrimSpace(user.Email)
		if NormalizeEmail(previous) == email {
			return nil
		}
		if err := ensureEmailAvailableWithTx(tx, email, userId); err != nil {
			return err
		}
		return tx.Model(&User{}).Where("id = ?", userId).Update("email", email).Error
	})
	return previous, err
}

func ensureEmailAvailableWithTx(tx *gorm.DB, email string, excludeUserID int) error {
	email = NormalizeEmail(email)
	if email == "" {
		return nil
	}
	query := emailQuery(tx, email)
	if excludeUserID > 0 {
		query = query.Where("id <> ?", excludeUserID)
	}
	var count int64
	if err := query.Count(&count).Error; err != nil {
		return err
	}
	if count > 0 {
		return ErrEmailAlreadyTaken
	}
	return nil
}

// NewAffCode returns the invite code of a new account. The column is unique and
// MySQL ignores the case: with four characters, the length of older codes, one
// sign-up in a hundred hit a taken one at about ten thousand accounts.
func NewAffCode() string {
	return common.GetRandomString(8)
}

// ExplainTakenAccountValue replaces the database's own text for a value of the
// users table that another account has already.
func ExplainTakenAccountValue(err error) error {
	switch index, taken := takenUniqueIndex(err); {
	case !taken:
		return err
	case strings.Contains(index, "username"):
		return ErrUsernameTaken
	default:
		return ErrAccountValueTaken
	}
}

func (user *User) Insert(inviterId int) error {
	if err := DB.Transaction(func(tx *gorm.DB) error {
		return withNormalizedEmailLock(tx, user.Email, func(tx *gorm.DB) error {
			if err := user.prepareForInsert(tx); err != nil {
				return err
			}
			user.Quota = common.QuotaForNewUser
			user.AffCode = NewAffCode()

			// 初始化用户设置，包括默认的边栏配置
			if user.Setting == "" {
				defaultSetting := dto.UserSetting{}
				// 这里暂时不设置SidebarModules，因为需要在用户创建后根据角色设置
				user.SetSetting(defaultSetting)
			}

			return ExplainTakenAccountValue(tx.Create(user).Error)
		})
	}); err != nil {
		return err
	}

	user.finishInsert(inviterId)
	return nil
}

func (user *User) finishInsert(inviterId int) {
	// 用户创建成功后，根据角色初始化边栏配置
	// 需要重新获取用户以确保有正确的ID和Role
	var createdUser User
	if err := DB.Where("username = ?", user.Username).First(&createdUser).Error; err == nil {
		// 生成基于角色的默认边栏配置
		defaultSidebarConfig := generateDefaultSidebarConfigForRole(createdUser.Role)
		if defaultSidebarConfig != "" {
			currentSetting := createdUser.GetSetting()
			currentSetting.SidebarModules = defaultSidebarConfig
			// Only the setting column (and a cached copy of the user): writing
			// the snapshot back whole would enable again a new user an invite
			// abuse check disabled after the read, and bump its auth version.
			if err := UpdateUserSetting(createdUser.Id, currentSetting); err != nil {
				common.SysError(common.LogText("failed to initialize the sidebar config for new user %s: %v", createdUser.Username, err))
			} else {
				common.SysLog(common.LogText("initialized the sidebar config for new user %s (role: %d)", createdUser.Username, createdUser.Role))
			}
		}
	}

	if common.QuotaForNewUser > 0 {
		RecordLog(user.Id, LogTypeSystem, common.NewMessage("New user sign-up bonus {{quota}}", map[string]any{"quota": logger.FormatQuota(common.QuotaForNewUser)}))
	}
	if inviterId != 0 && operation_setting.IsPaymentComplianceConfirmed() {
		HandleInviteRegistration(user.Id, inviterId)
	}
	user.applyInviteAbuseRuleAfterSignUp(inviterId)
}

func (user *User) FinishInsert(inviterId int) {
	user.finishInsert(inviterId)
}

// InsertWithTx inserts a new user within an existing transaction.
// This is used for OAuth registration where user creation and binding need to be atomic.
// Post-creation tasks (sidebar config, logs, inviter rewards) are handled after the transaction commits.
func (user *User) InsertWithTx(tx *gorm.DB, inviterId int) error {
	return withNormalizedEmailLock(tx, user.Email, func(tx *gorm.DB) error {
		if err := user.prepareForInsert(tx); err != nil {
			return err
		}
		user.Quota = common.QuotaForNewUser
		user.AffCode = NewAffCode()

		// 初始化用户设置
		if user.Setting == "" {
			defaultSetting := dto.UserSetting{}
			user.SetSetting(defaultSetting)
		}

		return ExplainTakenAccountValue(tx.Create(user).Error)
	})
}

// FinalizeOAuthUserCreation performs post-transaction tasks for OAuth user creation.
// This should be called after the transaction commits successfully.
func (user *User) FinalizeOAuthUserCreation(inviterId int) {
	// 用户创建成功后，根据角色初始化边栏配置
	var createdUser User
	if err := DB.Where("id = ?", user.Id).First(&createdUser).Error; err == nil {
		defaultSidebarConfig := generateDefaultSidebarConfigForRole(createdUser.Role)
		if defaultSidebarConfig != "" {
			currentSetting := createdUser.GetSetting()
			currentSetting.SidebarModules = defaultSidebarConfig
			// Only the setting column, as in finishInsert.
			if err := UpdateUserSetting(createdUser.Id, currentSetting); err != nil {
				common.SysError(common.LogText("failed to initialize the sidebar config for new user %s: %v", createdUser.Username, err))
			} else {
				common.SysLog(common.LogText("initialized the sidebar config for new user %s (role: %d)", createdUser.Username, createdUser.Role))
			}
		}
	}

	if common.QuotaForNewUser > 0 {
		RecordLog(user.Id, LogTypeSystem, common.NewMessage("New user sign-up bonus {{quota}}", map[string]any{"quota": logger.FormatQuota(common.QuotaForNewUser)}))
	}
	if inviterId != 0 && operation_setting.IsPaymentComplianceConfirmed() {
		HandleInviteRegistration(user.Id, inviterId)
	}
	user.applyInviteAbuseRuleAfterSignUp(inviterId)
}

// Update saves the account and, when that changes its authentication, ends its
// sessions. alsoInTx commits together with the account or not at all.
func (user *User) Update(updatePassword bool, alsoInTx ...func(tx *gorm.DB) error) error {
	var previousAuthVersion int64
	if err := DB.Model(&User{}).Where("id = ?", user.Id).Select("auth_version").Find(&previousAuthVersion).Error; err != nil {
		return err
	}
	if err := DB.Transaction(func(tx *gorm.DB) error {
		if err := user.UpdateWithTx(tx, updatePassword); err != nil {
			return err
		}
		for _, also := range alsoInTx {
			if err := also(tx); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return err
	}
	if err := updateUserCache(*user); err != nil {
		return err
	}
	if user.AuthVersion > previousAuthVersion {
		_, err := RevokeAllUserSessions(user.Id, "user_security_changed")
		return err
	}
	return nil
}

// DisableUserBySystem disables an enabled account that is not an
// administrator for an automatic rule and ends its access the way an
// administrator's "disable" does: the authentication version moves on, the
// cached user is republished, browser sessions are revoked with reason and
// cached API tokens are dropped. conditions are the rule's own exemptions;
// they belong to the same conditional update, so an exemption granted after
// the rule loaded the account still holds. It reports whether this call
// disabled the account; a disabled, deleted, administrator or exempt account
// is left alone, so repeated or concurrent runs are harmless. Failures after
// the commit are logged: the disabled status already refuses the account
// everywhere.
func DisableUserBySystem(userId int, reason string, conditions ...clause.Expression) (bool, error) {
	disabled := false
	err := DB.Transaction(func(tx *gorm.DB) error {
		query := tx.Model(&User{}).Where("id = ? AND status = ? AND role < ?", userId, common.UserStatusEnabled, common.RoleAdminUser)
		for _, condition := range conditions {
			query = query.Where(condition)
		}
		result := query.Update("status", common.UserStatusDisabled)
		if result.Error != nil || result.RowsAffected != 1 {
			return result.Error
		}
		disabled = true
		_, err := IncrementUserAuthVersionWithTx(tx, userId)
		return err
	})
	if err != nil || !disabled {
		return false, err
	}
	if err := PublishUserAuthCache(userId); err != nil {
		common.SysError(common.LogText("failed to publish the auth cache of user %d: %v", userId, err))
	}
	if _, err := RevokeAllUserSessions(userId, reason); err != nil {
		common.SysError(common.LogText("failed to revoke the sessions of user %d: %v", userId, err))
	}
	if err := InvalidateUserTokensCache(userId); err != nil {
		common.SysError(common.LogText("failed to invalidate tokens cache for user %d: %s", userId, err.Error()))
	}
	return true, nil
}

func (user *User) UpdateWithTx(tx *gorm.DB, updatePassword bool) error {
	var err error
	if updatePassword {
		user.Password, err = common.HashAccountPassword(user.Password)
		if err != nil {
			return err
		}
	}
	newUser := *user
	current := User{}
	if err = tx.First(&current, user.Id).Error; err != nil {
		return err
	}
	// Updates(struct) ignores zero values. Match that behavior when deciding
	// whether this request actually changes authentication-sensitive state;
	// partial self-profile updates intentionally leave role/status/group empty.
	authChanged := (updatePassword && current.Password != newUser.Password) ||
		(newUser.Role != 0 && current.Role != newUser.Role) ||
		(newUser.Status != 0 && current.Status != newUser.Status) ||
		(newUser.Group != "" && current.Group != newUser.Group)
	if authChanged {
		newUser.AuthVersion, err = IncrementUserAuthVersionWithTx(tx, user.Id)
		if err != nil {
			return err
		}
	}
	if err = tx.Model(&current).Omit(
		"access_token",
		"quota",
		"used_quota",
		"request_count",
		"aff_count",
		"aff_quota",
		"aff_history",
		"auth_version",
		"wallet_spent_quota",
		"wallet_used_at",
		"bonus_spent_cursor",
		"bonus_settled_at",
		"bonus_settled_from",
		"bonus_settled_paid",
		"access_restrictions",
	).Updates(newUser).Error; err != nil {
		return err
	}
	return tx.First(user, user.Id).Error
}

func (user *User) Edit(updatePassword bool) error {
	var previousAuthVersion int64
	if err := DB.Model(&User{}).Where("id = ?", user.Id).Select("auth_version").Find(&previousAuthVersion).Error; err != nil {
		return err
	}
	if err := DB.Transaction(func(tx *gorm.DB) error {
		return user.EditWithTx(tx, updatePassword)
	}); err != nil {
		return err
	}
	if err := updateUserCache(*user); err != nil {
		return err
	}
	if user.AuthVersion > previousAuthVersion {
		_, err := RevokeAllUserSessions(user.Id, "user_security_changed")
		return err
	}
	return nil
}

func (user *User) EditWithTx(tx *gorm.DB, updatePassword bool) error {
	var err error
	if updatePassword {
		user.Password, err = common.HashAccountPassword(user.Password)
		if err != nil {
			return err
		}
	}

	newUser := *user
	updates := map[string]any{
		"username":     newUser.Username,
		"display_name": newUser.DisplayName,
		"group":        newUser.Group,
		"remark":       newUser.Remark,
	}
	if updatePassword {
		updates["password"] = newUser.Password
	}

	current := User{}
	if err = tx.First(&current, user.Id).Error; err != nil {
		return err
	}
	authChanged := (updatePassword && current.Password != newUser.Password) || current.Group != newUser.Group
	if authChanged {
		newUser.AuthVersion, err = IncrementUserAuthVersionWithTx(tx, user.Id)
		if err != nil {
			return err
		}
	}
	if err = tx.Model(&current).Updates(updates).Error; err != nil {
		return err
	}
	return tx.First(user, user.Id).Error
}

func (user *User) ClearBinding(bindingType string) error {
	if user.Id == 0 {
		return errors.New("user id is empty")
	}

	bindingColumnMap := map[string]string{
		"email":    "email",
		"github":   "github_id",
		"discord":  "discord_id",
		"oidc":     "oidc_id",
		"wechat":   "wechat_id",
		"telegram": "telegram_id",
		"linuxdo":  "linux_do_id",
	}

	column, ok := bindingColumnMap[bindingType]
	if !ok {
		return errors.New("invalid binding type")
	}

	if err := DB.Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(&User{}).Where("id = ?", user.Id).Update(column, "").Error; err != nil {
			return err
		}
		if bindingType == ExternalIdentityProviderTelegram {
			return ReleaseExternalIdentityWithTx(tx, ExternalIdentityProviderTelegram, user.Id)
		}
		return nil
	}); err != nil {
		return err
	}

	if err := DB.Where("id = ?", user.Id).First(user).Error; err != nil {
		return err
	}

	return updateUserCache(*user)
}

func (user *User) Delete() (int64, error) {
	return user.delete(nil)
}

func DeleteUserForSession(identity AuthSessionIdentity) (int64, error) {
	user := User{Id: identity.UserID}
	return user.delete(&identity)
}

func (user *User) delete(identity *AuthSessionIdentity) (int64, error) {
	if user.Id == 0 {
		return 0, common.NewMessage("ID is empty!")
	}
	var nextAuthVersion int64
	var revokedAccessTokens int64
	if err := DB.Transaction(func(tx *gorm.DB) error {
		if identity != nil {
			if err := ValidateAuthSessionWithTx(tx, *identity); err != nil {
				return err
			}
			var role int
			if err := tx.Model(&User{}).Where("id = ?", user.Id).Select("role").Scan(&role).Error; err != nil {
				return err
			}
			if role == common.RoleRootUser {
				return ErrCannotDeleteRootUser
			}
		}
		var err error
		nextAuthVersion, err = IncrementUserAuthVersionWithTx(tx, user.Id)
		if err != nil {
			return err
		}
		revokedAccessTokens, err = DeleteUserAccessTokensWithTx(tx, user.Id)
		if err != nil {
			return err
		}
		return tx.Delete(user).Error
	}); err != nil {
		return 0, err
	}
	if err := publishCommittedUserAuthVersion(user.Id, nextAuthVersion); err != nil {
		return revokedAccessTokens, err
	}
	if _, err := RevokeAllUserSessions(user.Id, "user_deleted"); err != nil {
		return revokedAccessTokens, err
	}
	return revokedAccessTokens, invalidateUserCache(user.Id)
}

// HardDelete permanently deletes the user. alsoInTx, when not nil, runs in the
// same transaction for rows another package keeps about the user (its
// authorization rows), so they are deleted with the user or not at all.
func (user *User) HardDelete(alsoInTx func(tx *gorm.DB) error) (int64, error) {
	if user.Id == 0 {
		return 0, common.NewMessage("ID is empty!")
	}
	var tokens []Token
	var deletedAuthVersion int64
	var revokedAccessTokens int64
	err := DB.Transaction(func(tx *gorm.DB) error {
		var err error
		deletedAuthVersion, err = IncrementUserAuthVersionWithTx(tx, user.Id)
		if err != nil {
			return err
		}
		revokedAccessTokens, err = DeleteUserAccessTokensWithTx(tx, user.Id)
		if err != nil {
			return err
		}
		if common.RedisEnabled {
			if err := tx.Unscoped().Select("id", commonKeyCol).Where("user_id = ?", user.Id).Find(&tokens).Error; err != nil {
				return err
			}
		}
		if err := deleteUserAuthenticationData(tx, user.Id); err != nil {
			return err
		}
		if err := tx.Unscoped().Delete(user).Error; err != nil {
			return err
		}
		if alsoInTx != nil {
			return alsoInTx(tx)
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	if err := publishCommittedUserAuthVersion(user.Id, deletedAuthVersion); err != nil {
		common.SysError(common.LogText("failed to publish auth tombstone after hard deleting user %d: %v", user.Id, err))
	}
	if err := invalidateTokensCache(tokens); err != nil {
		common.SysError(common.LogText("failed to invalidate token cache after hard deleting user %d: %v", user.Id, err))
	}
	if err := invalidateUserCache(user.Id); err != nil {
		common.SysError(common.LogText("failed to invalidate user cache after hard deleting user %d: %v", user.Id, err))
	}
	return revokedAccessTokens, nil
}

func deleteUserAuthenticationData(tx *gorm.DB, userId int) error {
	if err := releaseAllExternalIdentitiesWithTx(tx, userId); err != nil {
		return err
	}
	for _, authenticationData := range []any{
		&TwoFABackupCode{},
		&TwoFA{},
		&UserSession{},
		&AuthFlow{},
		&PasskeyCredential{},
		&Token{},
	} {
		if err := tx.Unscoped().Where("user_id = ?", userId).Delete(authenticationData).Error; err != nil {
			return err
		}
	}
	return deleteUserOAuthBindingsByUserId(tx, userId)
}

// ValidateAndFill check password & user status
func (user *User) ValidateAndFill() (err error) {
	password := user.Password
	username := strings.TrimSpace(user.Username)
	if username == "" || password == "" {
		return ErrUserEmptyCredentials
	}
	found, err := FindPasswordLoginUser(username)
	if err != nil {
		return err
	}
	if found == nil {
		return ErrInvalidCredentials
	}
	*user = *found
	if err := user.CheckLoginPassword(password); err != nil {
		return ErrInvalidCredentials
	}
	return nil
}

// FindPasswordLoginUser returns the account a password login names by
// username or email, nil when none does. A username is looked up first, as
// the database compares it; an identifier with "@" that names no username
// must then be the exact stored address of one account (GetUniqueUserByEmail):
// a look-alike an accent-insensitive collation matches, or an address several
// accounts share, names no account.
func FindPasswordLoginUser(identifier string) (*User, error) {
	identifier = strings.TrimSpace(identifier)
	if identifier == "" {
		return nil, ErrUserEmptyCredentials
	}
	var user User
	err := DB.Where("username = ?", identifier).First(&user).Error
	if err == nil {
		return &user, nil
	}
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, fmt.Errorf("%w: %v", ErrDatabase, err)
	}
	if !strings.Contains(identifier, "@") {
		return nil, nil
	}
	found, err := GetUniqueUserByEmail(identifier)
	if errors.Is(err, ErrEmailNotFound) || errors.Is(err, ErrEmailAmbiguous) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrDatabase, err)
	}
	return found, nil
}

// CheckLoginPassword checks the password of a password login. It returns
// ErrInvalidCredentials for a nil user, an unset or a wrong password, and
// ErrLoginUserDisabled when the password is right but the account is not
// enabled. A nil user or an unset password is compared with a dummy hash
// first, so every answer costs one password hash comparison and the time
// does not tell whether the account exists.
func (user *User) CheckLoginPassword(password string) error {
	if user == nil || user.Password == "" {
		common.ValidatePasswordAndHash(password, loginDummyPasswordHash())
		return ErrInvalidCredentials
	}
	if !common.ValidatePasswordAndHash(password, user.Password) {
		return ErrInvalidCredentials
	}
	if user.Status != common.UserStatusEnabled {
		return ErrLoginUserDisabled
	}
	return nil
}

// loginDummyPassword is the hash of a random password, made at first use
// with the same algorithm as new account passwords.
var loginDummyPassword struct {
	once sync.Once
	hash string
}

func loginDummyPasswordHash() string {
	loginDummyPassword.once.Do(func() {
		hash, err := common.HashAccountPassword(common.GetRandomString(32))
		if err != nil {
			hash, _ = common.Password2Hash(common.GetRandomString(32))
		}
		loginDummyPassword.hash = hash
	})
	return loginDummyPassword.hash
}

func (user *User) FillUserById() error {
	if user.Id == 0 {
		return common.NewMessage("ID is empty!")
	}
	DB.Where(User{Id: user.Id}).First(user)
	return nil
}

func (user *User) FillUserByEmail() error {
	if user.Email == "" {
		return common.NewMessage("Email is empty!")
	}
	matched, err := GetUniqueUserByEmail(user.Email)
	if err != nil {
		return err
	}
	*user = *matched
	return nil
}

func (user *User) FillUserByGitHubId() error {
	if user.GitHubId == "" {
		return common.NewMessage("GitHub ID is empty!")
	}
	DB.Where(User{GitHubId: user.GitHubId}).First(user)
	return nil
}

func (user *User) FillUserByDiscordId() error {
	if user.DiscordId == "" {
		return common.NewMessage("Discord ID is empty!")
	}
	DB.Where(User{DiscordId: user.DiscordId}).First(user)
	return nil
}

func (user *User) FillUserByOidcId() error {
	if user.OidcId == "" {
		return common.NewMessage("OIDC ID is empty!")
	}
	DB.Where(User{OidcId: user.OidcId}).First(user)
	return nil
}

func (user *User) FillUserByWeChatId() error {
	if user.WeChatId == "" {
		return common.NewMessage("WeChat ID is empty!")
	}
	DB.Where(User{WeChatId: user.WeChatId}).First(user)
	return nil
}

func (user *User) FillUserByTelegramId() error {
	if user.TelegramId == "" {
		return common.NewMessage("Telegram ID is empty!")
	}
	err := DB.Where(User{TelegramId: user.TelegramId}).First(user).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return common.NewMessage("This Telegram account is not linked. Sign in using another method and link it first.")
	}
	return nil
}

func IsEmailAlreadyTaken(email string) bool {
	count, err := CountUsersByEmail(email)
	return err == nil && count > 0
}

// GetUniqueUserByEmail returns the only account whose stored address equals
// the given one after NormalizeEmail. A database collation may also match
// variants (accents, full-width letters); those are not the account's
// address, so they are dropped and never receive its reset link.
func GetUniqueUserByEmail(email string) (*User, error) {
	email = NormalizeEmail(email)
	if email == "" {
		return nil, ErrEmailNotFound
	}
	var candidates []User
	if err := DB.Where("LOWER(email) = ?", email).Find(&candidates).Error; err != nil {
		return nil, err
	}
	// Compare normalized emails in Go so accent-insensitive database collations
	// (such as MySQL's utf8mb4_0900_ai_ci) cannot match look-alike addresses.
	var matched *User
	for i := range candidates {
		if NormalizeEmail(candidates[i].Email) != email {
			continue
		}
		if matched != nil {
			return nil, ErrEmailAmbiguous
		}
		matched = &candidates[i]
	}
	if matched == nil {
		return nil, ErrEmailNotFound
	}
	return matched, nil
}

// The Is*IdAlreadyTaken lookups include deleted accounts: signing in with the
// provider ID of a deleted account must report the deleted account rather
// than sign up a new one, and the ID cannot be bound to another account. An
// ID that several accounts hold (a deleted and a live one) is taken as well.

func IsWeChatIdAlreadyTaken(wechatId string) bool {
	return DB.Unscoped().Where("wechat_id = ?", wechatId).Find(&User{}).RowsAffected > 0
}

func IsGitHubIdAlreadyTaken(githubId string) bool {
	return DB.Unscoped().Where("github_id = ?", githubId).Find(&User{}).RowsAffected > 0
}

func IsDiscordIdAlreadyTaken(discordId string) bool {
	return DB.Unscoped().Where("discord_id = ?", discordId).Find(&User{}).RowsAffected > 0
}

func IsOidcIdAlreadyTaken(oidcId string) bool {
	return DB.Unscoped().Where("oidc_id = ?", oidcId).Find(&User{}).RowsAffected > 0
}

func IsTelegramIdAlreadyTaken(telegramId string) bool {
	return DB.Unscoped().Where("telegram_id = ?", telegramId).Find(&User{}).RowsAffected > 0
}

func ResetUserPasswordByEmail(email string, password string) error {
	_, err := ResetUserPasswordByEmailUser(email, password)
	return err
}

// ResetUserPasswordByEmailUser sets the password of the account with this
// address, revokes its sessions and returns the account.
func ResetUserPasswordByEmailUser(email string, password string) (*User, error) {
	if email == "" || password == "" {
		return nil, common.NewMessage("Email or password is empty!")
	}
	user, err := GetUniqueUserByEmail(email)
	if err != nil {
		return nil, err
	}
	hashedPassword, err := common.HashAccountPassword(password)
	if err != nil {
		return nil, err
	}
	if err = DB.Transaction(func(tx *gorm.DB) error {
		if _, err := IncrementUserAuthVersionWithTx(tx, user.Id); err != nil {
			return err
		}
		return tx.Model(&User{}).Where("id = ?", user.Id).Update("password", hashedPassword).Error
	}); err != nil {
		return nil, err
	}
	if err := PublishUserAuthCache(user.Id); err != nil {
		return nil, err
	}
	if _, err = RevokeAllUserSessions(user.Id, "password_reset"); err != nil {
		return nil, err
	}
	return user, nil
}

func IsAdmin(userId int) bool {
	if userId == 0 {
		return false
	}
	var user User
	err := DB.Where("id = ?", userId).Select("role").Find(&user).Error
	if err != nil {
		common.SysLog(common.LogText("no such user %s", err.Error()))
		return false
	}
	return user.Role >= common.RoleAdminUser
}

// ValidateAccessToken resolves a legacy plaintext access token. After the
// transition deadline it rejects every value without querying the database.
//
// Deprecated: 旧版面板访问令牌，仅在升级后的过渡期内使用；删除 users.access_token 列时一并移除。
func ValidateAccessToken(token string) (*User, error) {
	if token == "" {
		return nil, nil
	}
	if LegacyAccessTokensRetired(common.GetTimestamp()) {
		return nil, ErrLegacyAccessTokenRetired
	}
	token = strings.Replace(token, "Bearer ", "", 1)
	user := &User{}
	err := DB.Where("access_token = ?", token).First(user).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, fmt.Errorf("%w: %v", ErrDatabase, err)
	}
	return user, nil
}

// GetUserQuota gets quota from Redis first, falls back to DB if needed
func GetUserQuota(id int, fromDB bool) (quota int, err error) {
	if !fromDB && common.RedisEnabled {
		return getUserQuotaCache(id)
	}
	err = DB.Model(&User{}).Where("id = ?", id).Select("quota").Find(&quota).Error
	if err != nil {
		return 0, err
	}

	return quota, nil
}

func GetUserUsedQuota(id int) (quota int, err error) {
	err = DB.Model(&User{}).Where("id = ?", id).Select("used_quota").Find(&quota).Error
	return quota, err
}

func GetUserEmail(id int) (email string, err error) {
	err = DB.Model(&User{}).Where("id = ?", id).Select("email").Find(&email).Error
	return email, err
}

// GetUserGroup gets group from Redis first, falls back to DB if needed
func GetUserGroup(id int, fromDB bool) (group string, err error) {
	defer func() {
		// Update Redis cache asynchronously on successful DB read
		if shouldUpdateRedis(fromDB, err) {
			gopool.Go(func() {
				if err := RefreshUserGroupCache(id); err != nil {
					common.SysLog(common.LogText("failed to update user group cache: %s", err.Error()))
				}
			})
		}
	}()
	if !fromDB && common.RedisEnabled {
		group, err := getUserGroupCache(id)
		if err == nil {
			return group, nil
		}
		// Don't return error - fall through to DB
	}
	fromDB = true
	err = DB.Model(&User{}).Where("id = ?", id).Select(commonGroupCol).Find(&group).Error
	if err != nil {
		return "", err
	}

	return group, nil
}

// GetUserSetting gets setting from Redis first, falls back to DB if needed
func GetUserSetting(id int, fromDB bool) (settingMap dto.UserSetting, err error) {
	var setting string
	defer func() {
		// Update Redis cache asynchronously on successful DB read
		if shouldUpdateRedis(fromDB, err) {
			gopool.Go(func() {
				if err := PublishUserAuthCache(id); err != nil {
					common.SysLog(common.LogText("failed to update user setting cache: %s", err.Error()))
				}
			})
		}
	}()
	if !fromDB && common.RedisEnabled {
		setting, err := getUserSettingCache(id)
		if err == nil {
			return setting, nil
		}
		// Don't return error - fall through to DB
	}
	fromDB = true
	// can be nil setting
	var safeSetting sql.NullString
	err = DB.Model(&User{}).Where("id = ?", id).Select("setting").Find(&safeSetting).Error
	if err != nil {
		return settingMap, err
	}
	if safeSetting.Valid {
		setting = safeSetting.String
	} else {
		setting = ""
	}
	userBase := &UserBase{
		Setting: setting,
	}
	return userBase.GetSetting(), nil
}

// IncreaseUserQuota credits the wallet with quota that is NOT a usage refund
// (it leaves the wallet usage counter untouched). Billing refunds of usage
// charges must use RefundUserQuota instead, so expiring bonuses stay exact.
func IncreaseUserQuota(id int, quota int, db bool) (err error) {
	if quota < 0 {
		return errors.New("quota cannot be negative")
	}
	if err := common.ValidateWalletQuota(quota); err != nil {
		return err
	}
	if !db && common.BatchUpdateEnabled {
		addNewRecord(BatchUpdateTypeUserQuota, id, quota)
		if common.RedisEnabled {
			gopool.Go(func() {
				if err := cacheIncrUserQuota(id, int64(quota)); err != nil {
					common.SysLog(common.LogText("failed to increase user quota: %s", err.Error()))
				}
			})
		}
		return nil
	}
	if err := repeatTransaction(func(tx *gorm.DB) error { return increaseUserQuotaTx(tx, id, quota) }); err != nil {
		return err
	}
	if common.RedisEnabled {
		gopool.Go(func() {
			if err := cacheIncrUserQuota(id, int64(quota)); err != nil {
				common.SysLog(common.LogText("failed to increase user quota: %s", err.Error()))
			}
		})
	}
	return nil
}

func increaseUserQuotaTx(tx *gorm.DB, id int, quota int) error {
	result := tx.Model(&User{}).
		Where("id = ? AND quota <= ?", id, common.MaxWalletQuota-quota).
		Update("quota", gorm.Expr("quota + ?", quota))
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 1 {
		return nil
	}
	var count int64
	if err := tx.Model(&User{}).Where("id = ?", id).Count(&count).Error; err != nil {
		return err
	}
	if count == 0 {
		return gorm.ErrRecordNotFound
	}
	return ErrWalletQuotaLimitExceeded
}

// RefundUserQuota returns a USAGE charge to the wallet. chargedAt is a unix
// second at or before the moment the refunded charge was applied (0 when
// unknown). A refund of a charge applied after the last bonus settlement also
// lowers the wallet usage counter, so it nets exactly; a refund of a charge
// that settlement may have attributed gives the bonus back (bookWalletRefundTx);
// any other refund is paid balance and never offsets later bonus usage. In
// batch mode the refund is booked at the flush, the same way. Non-usage
// credits must use IncreaseUserQuota.
func RefundUserQuota(id int, quota int, chargedAt int64) error {
	if quota < 0 {
		return errors.New("quota cannot be negative")
	}
	if quota == 0 {
		return nil
	}
	if err := common.ValidateWalletQuota(quota); err != nil {
		return err
	}
	if common.BatchUpdateEnabled {
		if chargedAt > 0 {
			addWalletRefundRecord(id, quota, chargedAt)
		} else {
			addNewRecord(BatchUpdateTypeUserQuota, id, quota)
		}
	} else {
		done := false
		err := repeatTransaction(func(tx *gorm.DB) (err error) {
			if done, err = refundUnsettledChargeTx(tx, id, quota, chargedAt); err == nil && !done {
				return errNothingToCommit
			}
			return err
		})
		if err == nil && !done {
			err = repeatTransaction(func(tx *gorm.DB) error { return refundSettledChargeTx(tx, id, quota, chargedAt) })
		}
		if err != nil {
			return err
		}
	}
	if common.RedisEnabled {
		gopool.Go(func() {
			if err := cacheIncrUserQuota(id, int64(quota)); err != nil {
				common.SysLog(common.LogText("failed to increase user quota: %s", err.Error()))
			}
		})
	}
	return nil
}

// refundUnsettledChargeTx writes the refund of a usage charge that no bonus
// settlement has attributed, the common case, in one statement. It is false,
// and nothing is written, when the charge may be older than the last settlement:
// refundSettledChargeTx is for that. In a transaction it has to be the first
// statement on the user, for it locks like every other scoped UPDATE.
func refundUnsettledChargeTx(tx *gorm.DB, id int, quota int, chargedAt int64) (done bool, err error) {
	if chargedAt <= 0 {
		return true, increaseUserQuotaTx(tx, id, quota)
	}
	result := tx.Model(&User{}).
		Where("id = ? AND quota <= ? AND bonus_settled_at < ?", id, common.MaxWalletQuota-quota, chargedAt-bonusRefundSkewSeconds).
		Updates(map[string]any{
			"quota":              gorm.Expr("quota + ?", quota),
			"wallet_spent_quota": gorm.Expr("wallet_spent_quota - ?", quota),
		})
	return result.RowsAffected == 1, result.Error
}

// refundSettledChargeTx books a refund that may cross a settlement under the
// account lock.
func refundSettledChargeTx(tx *gorm.DB, id int, quota int, chargedAt int64) error {
	acct, err := lockBonusAccount(tx, id)
	if err != nil {
		return err
	}
	if acct.DeletedAt.Valid {
		return gorm.ErrRecordNotFound
	}
	if acct.Quota > common.MaxWalletQuota-int64(quota) {
		return ErrWalletQuotaLimitExceeded
	}
	booking, err := bookWalletRefundTx(tx, acct, int64(quota), chargedAt, common.GetTimestamp())
	if err != nil {
		return err
	}
	updates := map[string]any{"quota": gorm.Expr("quota + ?", quota)}
	if booking.spentDecrease > 0 {
		updates["wallet_spent_quota"] = gorm.Expr("wallet_spent_quota - ?", booking.spentDecrease)
	}
	if booking.paidDecrease > 0 {
		updates["bonus_settled_paid"] = gorm.Expr("bonus_settled_paid - ?", booking.paidDecrease)
	}
	return tx.Unscoped().Model(&User{}).Where("id = ?", id).Updates(updates).Error
}

// DecreaseUserQuota debits the wallet for USAGE: every caller must be billing.
// The same statement raises the wallet usage counter and the last-use time,
// so wallet bonuses are consumed first. A usage debit that bypasses this
// function, TryReserveUserQuota or the batch flush is invisible to bonus
// accounting and would let bonuses outlive their real use.
func DecreaseUserQuota(id int, quota int, db bool) (err error) {
	if quota < 0 {
		return errors.New("quota cannot be negative")
	}
	if quota == 0 {
		return nil
	}
	if !db && common.BatchUpdateEnabled {
		addWalletUsageDebitRecord(id, quota)
	} else if err := repeatTransaction(func(tx *gorm.DB) error {
		return tx.Model(&User{}).Where("id = ?", id).Updates(walletUsageDebitUpdates(quota)).Error
	}); err != nil {
		return err
	}
	if common.RedisEnabled {
		gopool.Go(func() {
			err := cacheDecrUserQuota(id, int64(quota))
			if err != nil {
				common.SysLog(common.LogText("failed to decrease user quota: %s", err.Error()))
			}
		})
	}
	return nil
}

// walletUsageDebitUpdates is the column set of a wallet usage debit: the
// balance goes down while the usage counter and last-use time move with it.
func walletUsageDebitUpdates(quota int) map[string]any {
	return map[string]any{
		"quota":              gorm.Expr("quota - ?", quota),
		"wallet_spent_quota": gorm.Expr("wallet_spent_quota + ?", quota),
		"wallet_used_at":     common.GetTimestamp(),
	}
}

func DeltaUpdateUserQuota(id int, delta int) (err error) {
	if delta == 0 {
		return nil
	}
	if delta > 0 {
		return IncreaseUserQuota(id, delta, false)
	} else {
		return DecreaseUserQuota(id, -delta, false)
	}
}

//func GetRootUserEmail() (email string) {
//	DB.Model(&User{}).Where("role = ?", common.RoleRootUser).Select("email").Find(&email)
//	return email
//}

func UpdateUserLastLoginAt(id int) {
	if err := DB.Model(&User{}).Where("id = ?", id).Update("last_login_at", common.GetTimestamp()).Error; err != nil {
		common.SysLog(common.LogText("failed to update user last_login_at: %s", err.Error()))
	}
}

func UpdateUserUsedQuotaAndRequestCount(id int, quota int) {
	if common.BatchUpdateEnabled {
		addNewRecord(BatchUpdateTypeUsedQuota, id, quota)
		addNewRecord(BatchUpdateTypeRequestCount, id, 1)
		return
	}
	updateUserUsedQuotaAndRequestCount(id, quota, 1)
}

// UpdateUserUsedQuota adjusts accumulated usage without changing request count.
func UpdateUserUsedQuota(id int, quota int) {
	if common.BatchUpdateEnabled {
		addNewRecord(BatchUpdateTypeUsedQuota, id, quota)
		return
	}
	updateUserUsedQuotaAndRequestCount(id, quota, 0)
}

func updateUserUsedQuotaAndRequestCount(id int, quota int, count int) {
	err := autocommit(DB).Model(&User{}).Where("id = ?", id).Updates(
		map[string]any{
			"used_quota":    gorm.Expr("used_quota + ?", quota),
			"request_count": gorm.Expr("request_count + ?", count),
		},
	).Error
	if err != nil {
		common.SysError(common.LogText("failed to add to the usage of user %d: used quota %+d, requests %+d: %s", id, quota, count, err.Error()))
	}
}

// batchedUserDeltas is one user's share of a batch flush.
type batchedUserDeltas struct {
	quota        int // balance delta, refunds included
	usedQuota    int
	requestCount int
	walletSpent  int // wallet usage debits (W)
	walletUses   int // number of usage debits
	refund       int // usage refunds with a known charge time
	refundAt     int // earliest charge time among those refunds
}

// updateUserQuotaUsedQuotaAndRequestCount flushes one user's batched deltas.
// Any debit counts as a use even when refunds net the flush to zero. Batched
// wallet usage reaches the bonus ledger only through this flush. Refunds whose
// charges all came after the last settlement lower W in the same single
// UPDATE; otherwise the flush books them under the account lock exactly like
// a direct refund, with the earliest charge time standing for all of them.
// IsWriteResultUnknown tells what its error means for the deltas.
func updateUserQuotaUsedQuotaAndRequestCount(db *gorm.DB, id int, deltas batchedUserDeltas) error {
	updates := map[string]any{
		"quota":         gorm.Expr("quota + ?", deltas.quota),
		"used_quota":    gorm.Expr("used_quota + ?", deltas.usedQuota),
		"request_count": gorm.Expr("request_count + ?", deltas.requestCount),
	}
	if deltas.walletUses > 0 {
		updates["wallet_used_at"] = common.GetTimestamp()
	}
	query := db.Model(&User{}).Where("id = ?", id)
	if deltas.refund > 0 {
		query = query.Where("bonus_settled_at < ?", int64(deltas.refundAt)-bonusRefundSkewSeconds)
	}
	if spent := deltas.walletSpent - deltas.refund; spent != 0 {
		updates["wallet_spent_quota"] = gorm.Expr("wallet_spent_quota + ?", spent)
	}
	result := query.Updates(updates)
	if result.Error == nil && deltas.refund > 0 && result.RowsAffected == 0 {
		return flushUserRefundsLocked(db, id, deltas)
	}
	return result.Error
}

// flushUserRefundsLocked applies a flush whose refunds may cross a bonus
// settlement. A missing or soft-deleted user is skipped, as the plain flush
// UPDATE would.
func flushUserRefundsLocked(db *gorm.DB, id int, deltas batchedUserDeltas) error {
	return transactOn(db, func(tx *gorm.DB) error {
		acct, err := lockBonusAccount(tx, id)
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		if acct.DeletedAt.Valid {
			return nil
		}
		now := common.GetTimestamp()
		acct.WalletSpentQuota += int64(deltas.walletSpent)
		booking, err := bookWalletRefundTx(tx, acct, int64(deltas.refund), int64(deltas.refundAt), now)
		if err != nil {
			return err
		}
		updates := map[string]any{
			"quota":         gorm.Expr("quota + ?", deltas.quota),
			"used_quota":    gorm.Expr("used_quota + ?", deltas.usedQuota),
			"request_count": gorm.Expr("request_count + ?", deltas.requestCount),
		}
		if deltas.walletUses > 0 {
			updates["wallet_used_at"] = now
		}
		if spent := int64(deltas.walletSpent) - booking.spentDecrease; spent != 0 {
			updates["wallet_spent_quota"] = gorm.Expr("wallet_spent_quota + ?", spent)
		}
		if booking.paidDecrease > 0 {
			updates["bonus_settled_paid"] = gorm.Expr("bonus_settled_paid - ?", booking.paidDecrease)
		}
		return tx.Unscoped().Model(&User{}).Where("id = ?", id).Updates(updates).Error
	})
}

// GetUsernameById gets username from Redis first, falls back to DB if needed
func GetUsernameById(id int, fromDB bool) (username string, err error) {
	defer func() {
		// Update Redis cache asynchronously on successful DB read
		if shouldUpdateRedis(fromDB, err) {
			gopool.Go(func() {
				if err := PublishUserAuthCache(id); err != nil {
					common.SysLog(common.LogText("failed to update user name cache: %s", err.Error()))
				}
			})
		}
	}()
	if !fromDB && common.RedisEnabled {
		username, err := getUserNameCache(id)
		if err == nil {
			return username, nil
		}
		// Don't return error - fall through to DB
	}
	fromDB = true
	err = DB.Model(&User{}).Where("id = ?", id).Select("username").Find(&username).Error
	if err != nil {
		return "", err
	}

	return username, nil
}

func IsLinuxDOIdAlreadyTaken(linuxDOId string) bool {
	var user User
	err := DB.Unscoped().Where("linux_do_id = ?", linuxDOId).First(&user).Error
	return !errors.Is(err, gorm.ErrRecordNotFound)
}

func (user *User) FillUserByLinuxDOId() error {
	if user.LinuxDOId == "" {
		return errors.New("linux do id is empty")
	}
	err := DB.Where("linux_do_id = ?", user.LinuxDOId).First(user).Error
	return err
}

func RootUserExists() bool {
	var user User
	err := DB.Where("role = ?", common.RoleRootUser).First(&user).Error
	if err != nil {
		return false
	}
	return true
}
