package controller

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/setting/ratio_setting"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

type partnerCreateUserRequest struct {
	Username     string `json:"username"`
	Password     string `json:"password"`
	DisplayName  string `json:"display_name"`
	InitialQuota int    `json:"initial_quota"`
	Role         int    `json:"role"`
	Remark       string `json:"remark"`
}
type partnerManageRequest struct {
	Action string `json:"action"`
	Status int    `json:"status"`
	Remark string `json:"remark"`
}
type partnerCreateTokenRequest struct {
	Name   string `json:"name"`
	Remark string `json:"remark"`
}
type partnerTokenStatusRequest struct {
	Action string `json:"action"`
	Status int    `json:"status"`
	Remark string `json:"remark"`
}
type partnerTopUpRequest struct {
	Amount            int    `json:"amount"`
	ExternalRequestId string `json:"external_request_id"`
	Remark            string `json:"remark"`
}

func partnerDefaultGroup() string { return strings.TrimSpace(os.Getenv("PARTNER_API_DEFAULT_GROUP")) }
func partnerCallerIP(c *gin.Context) string {
	if ip := c.GetString(middleware.PartnerCallerIPKey); ip != "" {
		return ip
	}
	return c.ClientIP()
}
func partnerRequestID(c *gin.Context) string {
	if requestId := c.GetString(common.RequestIdKey); requestId != "" {
		return requestId
	}
	return c.GetHeader(common.RequestIdKey)
}
func partnerError(c *gin.Context, msg string) {
	c.JSON(http.StatusOK, gin.H{"success": false, "message": msg})
}
func partnerConflict(c *gin.Context, msg string) {
	c.JSON(http.StatusConflict, gin.H{"success": false, "message": msg})
}
func requirePartnerGroup(c *gin.Context) (string, bool) {
	group := partnerDefaultGroup()
	if group == "" {
		partnerError(c, "PARTNER_API_DEFAULT_GROUP is not configured")
		return "", false
	}
	return group, true
}

func PartnerCreateUser(c *gin.Context) {
	group, ok := requirePartnerGroup(c)
	if !ok {
		return
	}
	req := partnerCreateUserRequest{}
	if err := common.DecodeJson(c.Request.Body, &req); err != nil {
		partnerError(c, "invalid request body")
		return
	}
	req.Username = strings.TrimSpace(req.Username)
	req.Password = strings.TrimSpace(req.Password)
	req.DisplayName = strings.TrimSpace(req.DisplayName)
	if req.Username == "" || req.Password == "" || req.InitialQuota < 0 {
		partnerError(c, "username and password are required, and initial_quota must not be negative")
		return
	}
	if req.Role >= common.RoleAdminUser {
		partnerError(c, "partner api cannot create admin or root users")
		return
	}
	user, err := model.CreatePartnerUser(req.Username, req.DisplayName, req.Password, req.InitialQuota, group)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	model.RecordPartnerAudit(user.Id, user.Username, "create_user", user.Username, partnerCallerIP(c), partnerRequestID(c), req.Remark)
	common.ApiSuccess(c, gin.H{"id": user.Id, "username": user.Username, "display_name": user.DisplayName, "status": user.Status, "group": user.Group, "quota": user.Quota})
}

func PartnerListUsers(c *gin.Context) {
	group, ok := requirePartnerGroup(c)
	if !ok {
		return
	}
	pageInfo := common.GetPageQuery(c)
	users, total, err := model.GetPartnerUsers(group, pageInfo)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	pageInfo.SetTotal(int(total))
	pageInfo.SetItems(users)
	common.ApiSuccess(c, pageInfo)
}
func PartnerSearchUsers(c *gin.Context) {
	group, ok := requirePartnerGroup(c)
	if !ok {
		return
	}
	pageInfo := common.GetPageQuery(c)
	users, total, err := model.SearchPartnerUsers(c.Query("keyword"), group, pageInfo.GetStartIdx(), pageInfo.GetPageSize())
	if err != nil {
		common.ApiError(c, err)
		return
	}
	pageInfo.SetTotal(int(total))
	pageInfo.SetItems(users)
	common.ApiSuccess(c, pageInfo)
}
func PartnerGetUser(c *gin.Context) {
	group, ok := requirePartnerGroup(c)
	if !ok {
		return
	}
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		common.ApiError(c, err)
		return
	}
	user, err := model.GetPartnerUserByID(id, group)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	common.ApiSuccess(c, user)
}

func PartnerManageUser(c *gin.Context) {
	group, user, ok := partnerUserFromID(c)
	if !ok {
		return
	}
	req := partnerManageRequest{}
	if err := common.DecodeJson(c.Request.Body, &req); err != nil {
		partnerError(c, "invalid request body")
		return
	}
	status, action, ok := normalizePartnerStatus(req.Action, req.Status, "user")
	if !ok {
		partnerError(c, "invalid user status action")
		return
	}
	user, err := model.SetPartnerUserStatusByID(user.Id, group, status)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	model.RecordPartnerAudit(user.Id, user.Username, action+"_user", user.Username, partnerCallerIP(c), partnerRequestID(c), req.Remark)
	common.ApiSuccess(c, gin.H{"id": user.Id, "username": user.Username, "status": user.Status})
}

func PartnerCreateToken(c *gin.Context) {
	group, user, ok := partnerUserFromID(c)
	if !ok {
		return
	}
	req := partnerCreateTokenRequest{}
	if err := common.DecodeJson(c.Request.Body, &req); err != nil {
		partnerError(c, "invalid request body")
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = fmt.Sprintf("partner-%d-%s", time.Now().Unix(), common.GetRandomString(6))
	}
	if len(name) > 50 {
		partnerError(c, "token name is too long")
		return
	}
	key, err := common.GenerateKey()
	if err != nil {
		common.ApiError(c, err)
		return
	}
	token := &model.Token{UserId: user.Id, Name: name, Key: model.HashTokenKeyForStorage(key), Status: common.TokenStatusEnabled, CreatedTime: common.GetTimestamp(), AccessedTime: common.GetTimestamp(), ExpiredTime: -1, UnlimitedQuota: true, Group: group}
	if err := token.Insert(); err != nil {
		common.ApiError(c, err)
		return
	}
	model.RecordPartnerAudit(user.Id, user.Username, "create_token", name, partnerCallerIP(c), partnerRequestID(c), req.Remark)
	common.ApiSuccess(c, gin.H{"user_id": user.Id, "username": user.Username, "name": name, "key": key})
}

func PartnerListTokens(c *gin.Context) {
	_, user, ok := partnerUserFromID(c)
	if !ok {
		return
	}
	pageInfo := common.GetPageQuery(c)
	tokens, err := model.GetAllUserTokens(user.Id, pageInfo.GetStartIdx(), pageInfo.GetPageSize())
	if err != nil {
		common.ApiError(c, err)
		return
	}
	total, _ := model.CountUserTokens(user.Id)
	pageInfo.SetTotal(int(total))
	pageInfo.SetItems(buildMaskedTokenResponses(tokens))
	common.ApiSuccess(c, pageInfo)
}
func PartnerSearchTokens(c *gin.Context) {
	_, user, ok := partnerUserFromID(c)
	if !ok {
		return
	}
	pageInfo := common.GetPageQuery(c)
	tokens, total, err := model.SearchUserTokens(user.Id, c.Query("keyword"), c.Query("token"), pageInfo.GetStartIdx(), pageInfo.GetPageSize())
	if err != nil {
		common.ApiError(c, err)
		return
	}
	pageInfo.SetTotal(int(total))
	pageInfo.SetItems(buildMaskedTokenResponses(tokens))
	common.ApiSuccess(c, pageInfo)
}
func PartnerGetToken(c *gin.Context) {
	_, _, token, ok := partnerTokenFromRequest(c)
	if !ok {
		return
	}
	common.ApiSuccess(c, buildMaskedTokenResponse(token))
}

func PartnerUpdateTokenStatus(c *gin.Context) {
	_, user, token, ok := partnerTokenFromRequest(c)
	if !ok {
		return
	}
	req := partnerTokenStatusRequest{}
	if err := common.DecodeJson(c.Request.Body, &req); err != nil {
		partnerError(c, "invalid request body")
		return
	}
	status, action, ok := normalizePartnerStatus(req.Action, req.Status, "token")
	if !ok {
		partnerError(c, "invalid token status action")
		return
	}
	if status == common.TokenStatusEnabled {
		if token.Status == common.TokenStatusExpired && token.ExpiredTime <= common.GetTimestamp() && token.ExpiredTime != -1 {
			partnerError(c, "expired token cannot be enabled")
			return
		}
		if token.Status == common.TokenStatusExhausted && token.RemainQuota <= 0 && !token.UnlimitedQuota {
			partnerError(c, "exhausted token cannot be enabled")
			return
		}
	}
	token.Status = status
	if err := token.Update(); err != nil {
		common.ApiError(c, err)
		return
	}
	model.RecordPartnerAudit(user.Id, user.Username, action+"_token", token.Name, partnerCallerIP(c), partnerRequestID(c), req.Remark)
	common.ApiSuccess(c, buildMaskedTokenResponse(token))
}
func PartnerDeleteToken(c *gin.Context) {
	_, user, token, ok := partnerTokenFromRequest(c)
	if !ok {
		return
	}
	if err := model.DeleteTokenById(token.Id, user.Id); err != nil {
		common.ApiError(c, err)
		return
	}
	model.RecordPartnerAudit(user.Id, user.Username, "delete_token", token.Name, partnerCallerIP(c), partnerRequestID(c), c.Query("remark"))
	c.JSON(http.StatusOK, gin.H{"success": true, "message": ""})
}

func PartnerTopUp(c *gin.Context) {
	_, user, ok := partnerUserFromID(c)
	if !ok {
		return
	}
	req := partnerTopUpRequest{}
	if err := common.DecodeJson(c.Request.Body, &req); err != nil {
		partnerError(c, "invalid request body")
		return
	}
	req.ExternalRequestId = strings.TrimSpace(req.ExternalRequestId)
	if req.Amount <= 0 || req.ExternalRequestId == "" {
		partnerError(c, "amount must be positive and external_request_id is required")
		return
	}
	if len(req.ExternalRequestId) > 200 {
		partnerError(c, "external_request_id is too long")
		return
	}
	result, err := model.PartnerTopUpUser(user, req.ExternalRequestId, req.Amount, req.Remark, partnerCallerIP(c), partnerRequestID(c))
	if err != nil {
		if errors.Is(err, model.ErrPartnerTopUpConflict) {
			partnerConflict(c, "external_request_id already exists with different parameters")
			return
		}
		common.ApiError(c, err)
		return
	}
	if !result.IdempotentReplay {
		model.RecordPartnerTopUpLog(user.Id, req.Amount, partnerCallerIP(c), req.ExternalRequestId)
		model.RecordPartnerAudit(user.Id, user.Username, "topup", req.ExternalRequestId, partnerCallerIP(c), partnerRequestID(c), req.Remark)
	}
	common.ApiSuccess(c, result)
}

func PartnerGetLogs(c *gin.Context) {
	group, ok := requirePartnerGroup(c)
	if !ok {
		return
	}
	pageInfo := common.GetPageQuery(c)
	logType, _ := strconv.Atoi(c.Query("type"))
	startTimestamp, _ := strconv.ParseInt(c.Query("start_timestamp"), 10, 64)
	endTimestamp, _ := strconv.ParseInt(c.Query("end_timestamp"), 10, 64)
	channel, _ := strconv.Atoi(c.Query("channel"))
	logs, total, err := model.GetAllLogs(logType, startTimestamp, endTimestamp, c.Query("model_name"), c.Query("username"), c.Query("token_name"), pageInfo.GetStartIdx(), pageInfo.GetPageSize(), channel, group, c.Query("request_id"), c.Query("upstream_request_id"))
	if err != nil {
		common.ApiError(c, err)
		return
	}
	pageInfo.SetTotal(int(total))
	pageInfo.SetItems(logs)
	common.ApiSuccess(c, pageInfo)
}
func PartnerGetLogsStat(c *gin.Context) {
	group, ok := requirePartnerGroup(c)
	if !ok {
		return
	}
	logType, _ := strconv.Atoi(c.Query("type"))
	startTimestamp, _ := strconv.ParseInt(c.Query("start_timestamp"), 10, 64)
	endTimestamp, _ := strconv.ParseInt(c.Query("end_timestamp"), 10, 64)
	channel, _ := strconv.Atoi(c.Query("channel"))
	stat, err := model.SumUsedQuota(logType, startTimestamp, endTimestamp, c.Query("model_name"), c.Query("username"), c.Query("token_name"), channel, group)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	common.ApiSuccess(c, gin.H{"quota": stat.Quota, "rpm": stat.Rpm, "tpm": stat.Tpm})
}
func PartnerGetModels(c *gin.Context) {
	group, ok := requirePartnerGroup(c)
	if !ok {
		return
	}
	groupRatio := ratio_setting.GetGroupRatio(group)
	items := make([]gin.H, 0)
	for _, pricing := range model.GetPricing() {
		if !common.StringsContains(pricing.EnableGroup, "all") && !common.StringsContains(pricing.EnableGroup, group) {
			continue
		}
		items = append(items, gin.H{"model_name": pricing.ModelName, "description": pricing.Description, "quota_type": pricing.QuotaType, "model_ratio": pricing.ModelRatio * groupRatio, "model_price": pricing.ModelPrice * groupRatio, "completion_ratio": pricing.CompletionRatio, "supported_endpoint_types": pricing.SupportedEndpointTypes, "availability_scope": "configured", "group": group, "group_ratio": groupRatio})
	}
	common.ApiSuccess(c, gin.H{"items": items, "availability_scope": "configured", "group": group})
}
func PartnerOverview(c *gin.Context) {
	group, ok := requirePartnerGroup(c)
	if !ok {
		return
	}
	overview, err := model.GetPartnerOverview(group, time.Now())
	if err != nil {
		common.ApiError(c, err)
		return
	}
	common.ApiSuccess(c, overview)
}

func partnerUserFromID(c *gin.Context) (string, *model.User, bool) {
	group, ok := requirePartnerGroup(c)
	if !ok {
		return "", nil, false
	}
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		common.ApiError(c, err)
		return group, nil, false
	}
	user, err := model.GetPartnerUserByID(id, group)
	if err != nil {
		common.ApiError(c, err)
		return group, nil, false
	}
	if user.Role >= common.RoleAdminUser {
		partnerError(c, "partner api cannot manage admin or root users")
		return group, nil, false
	}
	return group, user, true
}
func partnerTokenFromRequest(c *gin.Context) (string, *model.User, *model.Token, bool) {
	group, user, ok := partnerUserFromID(c)
	if !ok {
		return group, nil, nil, false
	}
	id, err := strconv.Atoi(c.Param("token_id"))
	if err != nil {
		common.ApiError(c, err)
		return group, user, nil, false
	}
	token, err := model.GetTokenByIds(id, user.Id)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			partnerError(c, "token not found")
			return group, user, nil, false
		}
		common.ApiError(c, err)
		return group, user, nil, false
	}
	return group, user, token, true
}
func normalizePartnerStatus(action string, status int, target string) (int, string, bool) {
	action = strings.ToLower(strings.TrimSpace(action))
	switch action {
	case "enable", "enabled":
		if target == "token" {
			return common.TokenStatusEnabled, "enable", true
		}
		return common.UserStatusEnabled, "enable", true
	case "disable", "disabled":
		if target == "token" {
			return common.TokenStatusDisabled, "disable", true
		}
		return common.UserStatusDisabled, "disable", true
	}
	if target == "token" {
		if status == common.TokenStatusEnabled {
			return common.TokenStatusEnabled, "enable", true
		}
		if status == common.TokenStatusDisabled {
			return common.TokenStatusDisabled, "disable", true
		}
		return 0, "", false
	}
	if status == common.UserStatusEnabled {
		return common.UserStatusEnabled, "enable", true
	}
	if status == common.UserStatusDisabled {
		return common.UserStatusDisabled, "disable", true
	}
	return 0, "", false
}
