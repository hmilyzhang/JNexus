// JNexus Ops Platform — By JJ Zhang, Version 1.0

package main

import (
	"flag"
	"fmt"
	"log"
	"os"

	"github.com/gin-gonic/gin"

	"jnexus/internal/bootstrap"
	"jnexus/internal/buildinfo"
	"jnexus/internal/config"
	"jnexus/internal/handler"
	"jnexus/internal/model"
	"jnexus/internal/service"

	// The container runtime image has no zoneinfo files: embed the tz database
	// so TZ=<zone> keeps working there (the fallback is only used when the
	// system database is missing, so hosts and dev machines are unaffected).
	_ "time/tzdata"
)

func main() {
	configPath := flag.String("config", "config.yaml", "配置文件路径")
	genkey := flag.Bool("genkey", false, "生成 32 字节 base64 主密钥后退出")
	init := flag.Bool("init", false, "容器引导：解析并持久化运行密钥、合并 CA 信任包，然后继续启动")
	showVersion := flag.Bool("version", false, "打印版本后退出")
	flag.Parse()

	if *showVersion {
		fmt.Println(buildinfo.Get())
		return
	}

	if *genkey {
		fmt.Println(model.GenAESKey())
		return
	}

	if *init {
		// Must run before the config loads: the secrets are handed over
		// through the same environment variables the config reads.
		if err := bootstrap.Run(bootstrap.OptionsFromEnv()); err != nil {
			log.Fatalf("%v", err)
		}
		if os.Getenv("JNEXUS_ENTRYPOINT_TEST") == "1" {
			fmt.Println("[init] TEST mode: setup complete")
			return
		}
	}

	if err := config.Load(*configPath); err != nil {
		log.Fatalf("加载配置失败: %v", err)
	}
	if _, err := config.AESKeyBytes(); err != nil {
		log.Fatalf("AES 主密钥配置错误: %v", err)
	}

	if err := model.Connect(config.Cfg.Database.DSN); err != nil {
		log.Fatalf("%v", err)
	}
	if err := model.Seed(); err != nil {
		log.Fatalf("初始化种子数据失败: %v", err)
	}
	if err := model.SeedConfig(); err != nil {
		log.Fatalf("初始化系统配置失败: %v", err)
	}
	if err := service.LoadDangerRules(); err != nil {
		log.Fatalf("加载危险命令规则失败: %v", err)
	}
	service.AutoConfigureOO()  // seed OpenObserve settings from ZO_ROOT_USER_* env (compose)
	service.StartScheduler()   // Cron job scheduler loop
	service.StartMonitorLoop() // Monitor scheduling loop (app monitoring + host resource collection)

	if err := os.MkdirAll(config.Cfg.Storage.UploadDir, 0755); err != nil {
		log.Fatalf("创建上传目录失败: %v", err)
	}

	gin.SetMode(gin.ReleaseMode)
	if config.Cfg.Server.Mode == "debug" {
		gin.SetMode(gin.DebugMode)
	}

	r := handler.SetupRouter()
	addr := fmt.Sprintf(":%d", config.Cfg.Server.Port)
	log.Printf("JNexus 服务已启动: http://0.0.0.0%s", addr)
	if err := r.Run(addr); err != nil {
		log.Fatalf("启动失败: %v", err)
	}
}
