package volcasset

import (
	"github.com/QuantumNous/new-api/common"
	"github.com/gin-gonic/gin"
)

// WriteError returns the Volcengine ResponseMetadata error envelope shared by
// signed root requests and Bearer asset requests.
func WriteError(c *gin.Context, status int, code, message string) {
	c.AbortWithStatusJSON(status, gin.H{
		"ResponseMetadata": gin.H{
			"RequestId": c.GetString(common.RequestIdKey),
			"Error": gin.H{
				"Code":    code,
				"Message": message,
			},
		},
	})
}
