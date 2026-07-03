package model

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/dto"
	"github.com/QuantumNous/new-api/logger"
	"github.com/shopspring/decimal"
	"gorm.io/gorm"
)

const PartnerPaymentMethod = "partner_api"

var ErrPartnerTopUpConflict = errors.New("partner topup external_request_id payload conflict")

type PartnerTopUpRecord struct {
	Id                int    `json:"id"`
	ExternalRequestId string `json:"external_request_id" gorm:"type:varchar(255);uniqueIndex"`
	UserId            int    `json:"user_id" gorm:"index"`
	Username          string `json:"username" gorm:"index"`
	Amount            int    `json:"amount"`
	Remark            string `json:"remark" gorm:"type:varchar(255)"`
	RequestHash       string `json:"request_hash" gorm:"type:varchar(64)"`
	TopUpId           int    `json:"topup_id" gorm:"index"`
	Response          string `json:"response" gorm:"type:text"`
	CallerIp          string `json:"caller_ip" gorm:"type:varchar(64)"`
	RequestId         string `json:"request_id" gorm:"type:varchar(64);index"`
	CreatedAt         int64  `json:"created_at" gorm:"bigint;index"`
}

type PartnerTopUpResult struct {
	ExternalRequestId string `json:"external_request_id"`
	UserId            int    `json:"user_id"`
	Username          string `json:"username"`
	Amount            int    `json:"amount"`
	Quota             int    `json:"quota"`
	TopUpId           int    `json:"topup_id"`
	IdempotentReplay  bool   `json:"idempotent_replay"`
}

type PartnerOverview struct {
	UsersTotal            int64 `json:"users_total"`
	UsersEnabled          int64 `json:"users_enabled"`
	TokensTotal           int64 `json:"tokens_total"`
	TokensEnabled         int64 `json:"tokens_enabled"`
	QuotaTotal            int64 `json:"quota_total"`
	UsedQuotaTotal        int64 `json:"used_quota_total"`
	TodayRequests         int64 `json:"today_requests"`
	TodayQuota            int64 `json:"today_quota"`
	TodayPromptTokens     int64 `json:"today_prompt_tokens"`
	TodayCompletionTokens int64 `json:"today_completion_tokens"`
	TodayErrors           int64 `json:"today_errors"`
}

func CreatePartnerUser(username string, displayName string, password string, initialQuota int, group string) (*User, error) {
	if username == "" || password == "" || group == "" {
		return nil, errors.New("invalid partner user")
	}
	if displayName == "" {
		displayName = username
	}
	exists, err := CheckUserExistOrDeleted(username, "")
	if err != nil {
		return nil, err
	}
	if exists {
		return nil, errors.New("username already exists")
	}
	hashedPassword, err := common.Password2Hash(password)
	if err != nil {
		return nil, err
	}
	user := &User{Username: username, Password: hashedPassword, DisplayName: displayName, Role: common.RoleCommonUser, Status: common.UserStatusEnabled, Group: group, Quota: initialQuota, AffCode: common.GetRandomString(4)}
	user.SetSetting(dto.UserSetting{SidebarModules: generateDefaultSidebarConfigForRole(common.RoleCommonUser)})
	if err := DB.Create(user).Error; err != nil {
		return nil, err
	}
	return user, nil
}

func GetPartnerUsers(group string, pageInfo *common.PageInfo) (users []*User, total int64, err error) {
	tx := DB.Model(&User{}).Where(commonGroupCol+" = ?", group)
	if err = tx.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	err = tx.Omit("password").Order("id desc").Limit(pageInfo.GetPageSize()).Offset(pageInfo.GetStartIdx()).Find(&users).Error
	return users, total, err
}

func SearchPartnerUsers(keyword string, group string, startIdx int, num int) (users []*User, total int64, err error) {
	tx := DB.Model(&User{}).Where(commonGroupCol+" = ?", group)
	if keyword != "" {
		like := "%" + keyword + "%"
		tx = tx.Where("username LIKE ? OR display_name LIKE ? OR email LIKE ?", like, like, like)
	}
	if err = tx.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	err = tx.Omit("password").Order("id desc").Limit(num).Offset(startIdx).Find(&users).Error
	return users, total, err
}

func GetPartnerUserByID(id int, group string) (*User, error) {
	user := &User{}
	err := DB.Omit("password").Where("id = ? AND "+commonGroupCol+" = ?", id, group).First(user).Error
	return user, err
}

func GetPartnerUserByUsername(username string, group string, selectAll bool) (*User, error) {
	user := &User{}
	tx := DB.Where("username = ? AND "+commonGroupCol+" = ?", username, group)
	if !selectAll {
		tx = tx.Omit("password")
	}
	err := tx.First(user).Error
	return user, err
}

func SetPartnerUserStatusByID(id int, group string, status int) (*User, error) {
	user, err := GetPartnerUserByID(id, group)
	if err != nil {
		return nil, err
	}
	if user.Role >= common.RoleAdminUser {
		return nil, errors.New("partner api cannot manage admin or root users")
	}
	if err := DB.Model(&User{}).Where("id = ? AND "+commonGroupCol+" = ?", id, group).Update("status", status).Error; err != nil {
		return nil, err
	}
	user.Status = status
	_ = updateUserCache(*user)
	_ = InvalidateUserTokensCache(user.Id)
	user.Password = ""
	return user, nil
}

func SetPartnerUserStatus(username string, group string, status int) (*User, error) {
	user, err := GetPartnerUserByUsername(username, group, true)
	if err != nil {
		return nil, err
	}
	if user.Role >= common.RoleAdminUser {
		return nil, errors.New("partner api cannot manage admin or root users")
	}
	user.Status = status
	if err := DB.Model(user).Select("status").Updates(user).Error; err != nil {
		return nil, err
	}
	_ = updateUserCache(*user)
	_ = InvalidateUserTokensCache(user.Id)
	user.Password = ""
	return user, nil
}

func PartnerTopUpUser(user *User, externalRequestId string, amount int, remark string, callerIp string, requestId string) (*PartnerTopUpResult, error) {
	payload := map[string]any{"user_id": user.Id, "amount": amount, "remark": remark, "external_request_id": externalRequestId, "partner_default_group": user.Group}
	payloadBytes, err := common.Marshal(payload)
	if err != nil {
		return nil, err
	}
	hash := fmt.Sprintf("%x", sha256.Sum256(payloadBytes))
	result := &PartnerTopUpResult{}
	err = DB.Transaction(func(tx *gorm.DB) error {
		existing := &PartnerTopUpRecord{}
		findErr := tx.Where("external_request_id = ?", externalRequestId).First(existing).Error
		if findErr == nil {
			if existing.RequestHash != hash {
				return ErrPartnerTopUpConflict
			}
			if err := common.Unmarshal([]byte(existing.Response), result); err != nil {
				return err
			}
			result.IdempotentReplay = true
			return nil
		}
		if !errors.Is(findErr, gorm.ErrRecordNotFound) {
			return findErr
		}
		now := common.GetTimestamp()
		topUp := &TopUp{UserId: user.Id, Amount: int64(amount), Money: decimal.NewFromInt(int64(amount)).Div(decimal.NewFromFloat(common.QuotaPerUnit)).InexactFloat64(), TradeNo: "partner:" + externalRequestId, PaymentMethod: PartnerPaymentMethod, PaymentProvider: PartnerPaymentMethod, CreateTime: now, CompleteTime: now, Status: common.TopUpStatusSuccess}
		if err := tx.Create(topUp).Error; err != nil {
			return err
		}
		if err := tx.Model(&User{}).Where("id = ?", user.Id).Update("quota", gorm.Expr("quota + ?", amount)).Error; err != nil {
			return err
		}
		result.ExternalRequestId, result.UserId, result.Username, result.Amount, result.Quota, result.TopUpId = externalRequestId, user.Id, user.Username, amount, user.Quota+amount, topUp.Id
		responseBytes, err := common.Marshal(result)
		if err != nil {
			return err
		}
		record := &PartnerTopUpRecord{ExternalRequestId: externalRequestId, UserId: user.Id, Username: user.Username, Amount: amount, Remark: remark, RequestHash: hash, TopUpId: topUp.Id, Response: string(responseBytes), CallerIp: callerIp, RequestId: requestId, CreatedAt: now}
		return tx.Create(record).Error
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

func RecordPartnerAudit(userId int, username string, action string, target string, callerIp string, requestId string, remark string) {
	group := ""
	if userId > 0 {
		if username == "" {
			username, _ = GetUsernameById(userId, false)
		}
		_ = DB.Model(&User{}).Where("id = ?", userId).Select(commonGroupCol).Scan(&group).Error
	}
	other := map[string]any{"partner_audit": map[string]any{"action": action, "target": target, "caller_ip": callerIp, "request_id": requestId, "remark": remark, "server_ip": common.GetIp(), "node_name": common.NodeName, "version": common.Version}}
	log := &Log{UserId: userId, Username: username, CreatedAt: common.GetTimestamp(), Type: LogTypeManage, Content: fmt.Sprintf("partner api %s %s", action, target), Group: group, Ip: callerIp, RequestId: requestId, Other: common.MapToJsonStr(other)}
	if err := LOG_DB.Create(log).Error; err != nil {
		common.SysLog("failed to record partner audit log: " + err.Error())
	}
}

func RecordPartnerTopUpLog(userId int, amount int, callerIp string, externalRequestId string) {
	username, _ := GetUsernameById(userId, false)
	group := ""
	_ = DB.Model(&User{}).Where("id = ?", userId).Select(commonGroupCol).Scan(&group).Error
	other := map[string]any{"admin_info": map[string]any{"server_ip": common.GetIp(), "node_name": common.NodeName, "caller_ip": callerIp, "payment_method": PartnerPaymentMethod, "external_request_id": externalRequestId, "version": common.Version}}
	log := &Log{UserId: userId, Username: username, CreatedAt: common.GetTimestamp(), Type: LogTypeTopup, Content: fmt.Sprintf("Partner API ?????????: %s", logger.FormatQuota(amount)), Group: group, Ip: callerIp, Other: common.MapToJsonStr(other)}
	if err := LOG_DB.Create(log).Error; err != nil {
		common.SysLog("failed to record partner topup log: " + err.Error())
	}
}

func GetPartnerOverview(group string, now time.Time) (overview PartnerOverview, err error) {
	if err = DB.Model(&User{}).Where(commonGroupCol+" = ?", group).Count(&overview.UsersTotal).Error; err != nil {
		return overview, err
	}
	if err = DB.Model(&User{}).Where(commonGroupCol+" = ? AND status = ?", group, common.UserStatusEnabled).Count(&overview.UsersEnabled).Error; err != nil {
		return overview, err
	}
	if err = DB.Table("tokens").Joins("JOIN users ON users.id = tokens.user_id").Where("users."+commonGroupCol+" = ? AND tokens.deleted_at IS NULL", group).Count(&overview.TokensTotal).Error; err != nil {
		return overview, err
	}
	if err = DB.Table("tokens").Joins("JOIN users ON users.id = tokens.user_id").Where("users."+commonGroupCol+" = ? AND tokens.deleted_at IS NULL AND tokens.status = ?", group, common.TokenStatusEnabled).Count(&overview.TokensEnabled).Error; err != nil {
		return overview, err
	}
	if err = DB.Model(&User{}).Where(commonGroupCol+" = ?", group).Select("COALESCE(SUM(quota), 0)").Scan(&overview.QuotaTotal).Error; err != nil {
		return overview, err
	}
	if err = DB.Model(&User{}).Where(commonGroupCol+" = ?", group).Select("COALESCE(SUM(used_quota), 0)").Scan(&overview.UsedQuotaTotal).Error; err != nil {
		return overview, err
	}
	start := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location()).Unix()
	consume := LOG_DB.Model(&Log{}).Where(logGroupCol+" = ? AND created_at >= ? AND type = ?", group, start, LogTypeConsume)
	if err = consume.Count(&overview.TodayRequests).Error; err != nil {
		return overview, err
	}
	today := struct{ Quota, PromptTokens, CompletionTokens int64 }{}
	if err = consume.Select("COALESCE(SUM(quota), 0) quota, COALESCE(SUM(prompt_tokens), 0) prompt_tokens, COALESCE(SUM(completion_tokens), 0) completion_tokens").Scan(&today).Error; err != nil {
		return overview, err
	}
	overview.TodayQuota, overview.TodayPromptTokens, overview.TodayCompletionTokens = today.Quota, today.PromptTokens, today.CompletionTokens
	if err = LOG_DB.Model(&Log{}).Where(logGroupCol+" = ? AND created_at >= ? AND type = ?", group, start, LogTypeError).Count(&overview.TodayErrors).Error; err != nil {
		return overview, err
	}
	return overview, nil
}
