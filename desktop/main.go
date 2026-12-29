package main

import (
	"context"
	"log"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"strings"

	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/menu"
	"github.com/wailsapp/wails/v2/pkg/menu/keys"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
	"github.com/wailsapp/wails/v2/pkg/options/mac"
	"github.com/wailsapp/wails/v2/pkg/runtime"
)

var defaultURL = "http://127.0.0.1:8788"

func main() {
	remoteRaw := strings.TrimSpace(os.Getenv("FLOCKR_URL"))
	if remoteRaw == "" {
		remoteRaw = defaultURL
	}
	target, err := url.Parse(remoteRaw)
	if err != nil {
		log.Fatal(err)
	}

	proxy := httputil.NewSingleHostReverseProxy(target)
	proxy.FlushInterval = -1
	baseDirector := proxy.Director
	proxy.Director = func(req *http.Request) {
		baseDirector(req)
		req.Host = target.Host
	}

	var appCtx context.Context

	appMenu := menu.NewMenu()
	appMenu.Append(menu.AppMenu())
	appMenu.Append(menu.EditMenu())
	viewMenu := appMenu.AddSubmenu("View")
	viewMenu.AddText("Reload", keys.CmdOrCtrl("r"), func(_ *menu.CallbackData) {
		if appCtx != nil {
			runtime.WindowReloadApp(appCtx)
		}
	})
	appMenu.Append(menu.WindowMenu())

	err = wails.Run(&options.App{
		Title:     "Flockr",
		Width:     1360,
		Height:    860,
		MinWidth:  960,
		MinHeight: 640,
		Menu:      appMenu,
		OnStartup: func(ctx context.Context) {
			appCtx = ctx
		},
		AssetServer: &assetserver.Options{
			Handler: proxy,
		},
		BackgroundColour: &options.RGBA{R: 255, G: 255, B: 255, A: 1},
		Mac: &mac.Options{
			TitleBar: mac.TitleBarDefault(),
			About: &mac.AboutInfo{
				Title:   "Flockr",
				Message: "Connected to " + remoteRaw,
			},
		},
	})
	if err != nil {
		log.Fatal(err)
	}
}
