package router

import (
	"github.com/QuantumNous/new-api/controller"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/service/volcasset"

	"github.com/gin-gonic/gin"
)

// SetVolcAssetRouter registers the official SDK root endpoint. The official
// gateway answers "/" for every body-carrying method: PUT/DELETE/PATCH
// process the body exactly like POST (probe19) and OPTIONS returns the fixed
// OptionRequest envelope (probe20); GET/HEAD stay on the web console.
func SetVolcAssetRouter(router *gin.Engine, relayHandler gin.HandlerFunc) {
	assetChain := []gin.HandlerFunc{
		middleware.RouteTag("relay"),
		middleware.VolcAssetTokenAuth(),
		middleware.PrepareVolcAssetRequest(),
		middleware.ModelRequestRateLimit(),
		middleware.Distribute(),
		relayHandler,
	}
	router.POST("/", assetChain...)
	router.PUT("/", assetChain...)
	router.DELETE("/", assetChain...)
	router.PATCH("/", assetChain...)
	router.OPTIONS("/", func(c *gin.Context) {
		volcasset.WriteOptionsRequest(c)
	})
}
func SetVideoRouter(router *gin.Engine) {
	SetVolcAssetRouter(router, controller.RelayVolcAsset)

	videoSharedRouter := router.Group("/v1")
	videoSharedRouter.Use(middleware.RouteTag("relay"))
	videoSharedRouter.Use(middleware.TokenAuth())
	videoSharedRouter.Use(middleware.SystemPerformanceCheck())
	videoSharedRouter.POST(
		"/video/generations",
		middleware.PinTaskPluginEndpoint(),
		middleware.TaskPluginEndpointOnly(middleware.ModelRequestRateLimit()),
		middleware.PrepareTaskPluginEndpoint(),
		middleware.Distribute(),
		func(c *gin.Context) {
			controller.RelayTaskPluginEndpoint(c, controller.RelayTask)
		},
	)

	videoV1Router := router.Group("/v1")
	videoV1Router.Use(middleware.RouteTag("relay"))
	videoV1Router.Use(middleware.TokenAuth(), middleware.Distribute())
	{
		videoV1Router.GET("/video/generations/:task_id", controller.RelayTaskFetch)
		videoV1Router.POST("/videos/:video_id/remix", controller.RelayTask)
	}
}
