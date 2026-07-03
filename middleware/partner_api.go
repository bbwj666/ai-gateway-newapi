package middleware

import (
	"crypto/subtle"
	"net"
	"net/http"
	"os"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/gin-gonic/gin"
)

const PartnerCallerIPKey = "partner_caller_ip"

func PartnerAPIAuth() gin.HandlerFunc {
	return func(c *gin.Context) {
		if !common.GetEnvOrDefaultBool("PARTNER_API_ENABLED", false) {
			partnerAPIReject(c, "partner api is disabled")
			return
		}
		token := os.Getenv("PARTNER_API_TOKEN")
		if token == "" {
			partnerAPIReject(c, "partner api token is not configured")
			return
		}
		authHeader := strings.TrimSpace(c.GetHeader("Authorization"))
		if !strings.HasPrefix(strings.ToLower(authHeader), "bearer ") {
			partnerAPIReject(c, "missing bearer authorization")
			return
		}
		provided := strings.TrimSpace(authHeader[len("Bearer "):])
		if subtle.ConstantTimeCompare([]byte(provided), []byte(token)) != 1 {
			partnerAPIReject(c, "invalid bearer authorization")
			return
		}
		callerIP := c.ClientIP()
		if !partnerIPAllowed(callerIP, os.Getenv("PARTNER_API_ALLOWED_IPS")) {
			partnerAPIReject(c, "caller ip is not allowed")
			return
		}
		c.Set(PartnerCallerIPKey, callerIP)
		c.Next()
	}
}

func partnerAPIReject(c *gin.Context, message string) {
	c.AbortWithStatusJSON(http.StatusOK, gin.H{"success": false, "message": message})
}

func partnerIPAllowed(callerIP string, allowed string) bool {
	ip := net.ParseIP(strings.TrimSpace(callerIP))
	if ip == nil {
		return false
	}
	for _, entry := range strings.FieldsFunc(allowed, func(r rune) bool { return r == ',' || r == '\n' || r == ';' || r == ' ' || r == '\t' }) {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		if strings.Contains(entry, "/") {
			_, network, err := net.ParseCIDR(entry)
			if err == nil && network.Contains(ip) {
				return true
			}
			continue
		}
		allowedIP := net.ParseIP(entry)
		if allowedIP != nil && allowedIP.Equal(ip) {
			return true
		}
	}
	return false
}
