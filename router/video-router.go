package router

import (
	"github.com/QuantumNous/new-api/controller"
	"github.com/QuantumNous/new-api/middleware"

	"github.com/gin-gonic/gin"
)

// SetVolcAssetRouter registers the official SDK root endpoint with a real relay handler.
func SetVolcAssetRouter(router *gin.Engine, relayHandler gin.HandlerFunc) {
	router.POST("/",
		middleware.RouteTag("relay"),
		middleware.VolcAssetTokenAuth(),
		middleware.PrepareVolcAssetRequest(),
		middleware.ModelRequestRateLimit(),
		middleware.Distribute(),
		relayHandler,
	)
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
