// router/api.go

package router

import (
	"go-backend/common"
	"go-backend/controller"
	"go-backend/middleware"
	// "go-backend/middleware"

	"github.com/gin-contrib/gzip"
	"github.com/gin-gonic/gin"
)

func SetAPIRouter(router *gin.Engine, serverController *controller.ServerController) {

	c := serverController
	router.Use(middleware.CORS())

	//testApi := router.Group("/test-api")
	//testApi.Use(gzip.Gzip(gzip.DefaultCompression),
	//	middleware.DebugMode(),
	//)
	//{
	//
	//}

	//client := mcapi.Group("/client")
	//client.Use(middleware.ClientAppAuth())
	//{
	//	client.GET("/getUserInfo", controller.GetUserInfo)
	//}

	// New Api SetRouter
	api := router.Group("/api")
	api.Use(gzip.Gzip(gzip.DefaultCompression),
		middleware.IpRateLimiter(common.GlobalApiRateLimitNum, common.GlobalApiRateLimitDuration),
		middleware.GlobalIPFilter(),
		middleware.UserAgentFilter(),
	)
	v1 := api.Group("/v1")
	apiPublic := v1.Group("/public")
	{
		apiPublic.GET("/finfo", controller.GetAllFabricVersions)
		apiPublic.GET("/vinfo", controller.GetAllVanillaVersions)
		apiPublic.GET("/versions/:loader", controller.GetVersions)
	}
	serverApi := v1.Group("/server")
	//serverApi.Use(middleware.ValidateJWTHeader())
	serverApi.Use(middleware.ValidateJWTV2())
	{
		serverApi.POST("/create", controller.CreateServer)
		serverApi.GET("/modpack/config", controller.ModpackConfig)
		serverApi.POST("/modpack/import", controller.ImportModpack)
		serverApi.DELETE("/del/:server_id", c.DeleteServerById)

		serverApi.GET("/status/:server_id", c.GetStatus)
		serverApi.POST("/stop/:server_id", c.Stop)
		serverApi.POST("/start/:server_id", c.Start)

		serverApi.GET("/list/backup/:server_id", c.ListServerBackup)
		serverApi.POST("/backup/:server_id", c.Backup)
		// Let backup name validation reject decoded slashes in the file name.
		serverApi.DELETE("/backup/:server_id/*file_name", c.DeleteBackup)
		serverApi.POST("/recover", c.SaveRollBack)

		serverApi.POST("/property/:server_id", c.GetServerProperties)
		serverApi.POST("/property/upload/:server_id", c.UploadProperty)

		serverApi.POST("/command/:server_id", c.SendCommand)
		serverApi.POST("/cmd/:server_id", c.SendCommand) // 舊版web 還在用舊的端口
		serverApi.GET("/usage/:server_id", c.ServerUsage)
		serverApi.GET("/log/:server_id", c.GetServerLog)
		serverApi.GET("/details/:server_id", controller.ServerDetails)
		serverApi.POST("/memory/:server_id", controller.EditServerMemory)
		serverApi.POST("/args/:server_id", controller.EditServerArgs)

	}
	serverMod := serverApi.Group("/mod")
	{
		serverMod.POST("/add/:server_id", c.AddMod)
		serverMod.POST("/remove/:server_id", c.DelMod)
		serverMod.POST("/update/:server_id", c.UpdateMod)
		serverMod.POST("/toggle/:server_id", c.ToggleMod) // Enable or disable a mod on the server
		serverMod.GET("/list/:server_id", c.ListMod)     // Query the list of mods installed on the server
		serverMod.GET("/job/:job_id", c.GetModInstallJob)
		serverMod.GET("/subscribe/:job_id", c.SubscribeModInstall)
	}

}
