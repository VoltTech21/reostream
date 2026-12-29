// Command reostream serves Reolink camera video as MPEG-TS over HTTP for
// every camera listed in a config file, reconnecting failed streams with
// backoff and never running two connections to the same stream at once.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"
	// The image has no zoneinfo, and light_hours is read on the local
	// clock, which TZ sets only if Go can find the zone.
	_ "time/tzdata"

	"github.com/VoltTech21/reostream/internal/baichuan"
	"github.com/VoltTech21/reostream/internal/config"
	"github.com/VoltTech21/reostream/internal/control"
	"github.com/VoltTech21/reostream/internal/frames"
	"github.com/VoltTech21/reostream/internal/homekit"
	"github.com/VoltTech21/reostream/internal/hub"
	"github.com/VoltTech21/reostream/internal/onvif"
	"github.com/VoltTech21/reostream/internal/presence"
	"github.com/VoltTech21/reostream/internal/rtsp"
	"github.com/VoltTech21/reostream/internal/server"
	"github.com/VoltTech21/reostream/internal/stream"
	"github.com/VoltTech21/reostream/internal/supervisor"
	"github.com/VoltTech21/reostream/internal/talk"
)

// defaultListen is used when neither the config file nor -listen sets one.
const defaultListen = "0.0.0.0:8560"

// defaultControlListen is the control page's listen address for a
// synthesized first-run config, when no config file exists at all yet (see
// resolveConfigPath and the no-config branch in main). AllowNoPassword is
// correct ONLY in that unclaimed state: there is no operator-set password
// to check because nobody has configured anything yet, and the page must
// still be reachable so someone can. The control page closes this off
// itself: while no config exists it sends every route to its claim screen,
// which only accepts the one-time token printed below, and claiming writes
// a password into a real config and starts requiring it in this same
// process. Do not read this as a general-purpose way to run the control
// page without a password.
const defaultControlListen = "0.0.0.0:8562"

// defaultRTSPListen is where a fresh install serves RTSP. Not 8554: that is
// go2rtc's port, and go2rtc is the usual thing reading from here.
const defaultRTSPListen = "0.0.0.0:8561"

// firstRunLogInterval is how often main repeats the "not yet claimed"
// message while the daemon is running on a synthesized config: loud enough
// that it turns up in `docker logs` without anyone going looking for it.
const firstRunLogInterval = 60 * time.Second

// runStopGrace bounds how long shutdown waits for Supervisor.Run to return
// after its context is canceled. Run does not return until every stream's
// stream-stop message has gone out, and that is what releases each camera's
// session; a shutdown that does not wait for it leaves every camera in the
// fleet, not just one, refusing its next connection for minutes. Every
// stream stops concurrently (one goroutine each), so this does not need to
// scale with the number of cameras, only with how long one stream-stop
// round trip takes.
const runStopGrace = 5 * time.Second

// headerTimeout bounds how long a client may take to send its request
// headers, so connections that trickle them in cannot pile up and hold
// the servers. Only the headers: a stream reader's response runs for as
// long as it watches.
const headerTimeout = 10 * time.Second

func main() {
	configFlag := flag.String("config", "", "path to the TOML config file (default: <data>/config.toml)")
	dataDir := flag.String("data", defaultDataDir(), "data directory; holds config.toml when -config is not set (default /data if it exists, else ./reostream-data)")
	listenOverride := flag.String("listen", "", "HTTP listen address, overriding the config file's")
	rtspListenOverride := flag.String("rtsp-listen", "", "RTSP listen address, overriding the config file's [rtsp].listen; turns RTSP on if the config has no [rtsp] section")
	controlListenOverride := flag.String("control-listen", "", "address for the page, overriding the config file's [control].listen. Symmetric with -listen; mostly useful for moving the page off 8562 without editing the config")
	saveListen := flag.Bool("save-listen", false, "write the -listen, -rtsp-listen and -control-listen addresses given on this command line into the existing config file, so later starts without them keep them. Off by default: without it the flags only override the file for this run")
	streamBase := flag.String("stream-base", "", "browser reachable base URL for live tiles, for example http://192.0.2.10:8560 (empty means the control page's own same-origin /stream/ mount, which is the right default; only set this to point tiles at a different listener)")
	basePath := flag.String("base-path", "", "serve the page under this path prefix, for example /reostream, overriding the config file's [control].base_path")
	haIngress := flag.Bool("ha-ingress", false, "trust Home Assistant's ingress proxy (172.30.32.2) to say the page's path prefix and to have signed the user in. Set by the Home Assistant add-on; nothing else should need it")
	recorderStreams := flag.Int("recorder-streams-per-connection", -1, fmt.Sprintf("how many streams one connection to an NVR or Home Hub carries before another is opened (default %d); 0 gives every stream its own connection, which a recorder that holds about ten connections runs out of. Cameras on their own always get one connection per stream", baichuan.DefaultMaxPreviews))
	flag.Parse()
	// The first line of every log, so a log pasted into an issue says what
	// it came from.
	log.Printf("reostream %s starting (%s/%s)", control.Version(), runtime.GOOS, runtime.GOARCH)
	stream.SetRecorderSharing(*recorderStreams)

	d, err := startup(*configFlag, *dataDir, *listenOverride, *rtspListenOverride, *controlListenOverride, *streamBase,
		pageOptions{basePath: *basePath, haIngress: *haIngress})
	if err != nil {
		fmt.Fprintf(os.Stderr, "reostream: %v\n", err)
		os.Exit(1)
	}
	if *saveListen {
		saveListenFlags(resolveConfigPath(*dataDir, *configFlag), *listenOverride, *rtspListenOverride, *controlListenOverride)
	}

	sigs := make(chan os.Signal, 1)
	// SIGHUP and SIGQUIT must be handled, not just SIGINT and SIGTERM: this
	// process is normally started over SSH, where a terminal disconnect or a
	// tmux detach sends SIGHUP, and Go's default action for an unhandled
	// SIGHUP or SIGQUIT terminates the process immediately with no defers
	// run. That skips every stream's stream-stop message, and the cameras
	// refuse new connections on those streams for minutes. This is not
	// hypothetical: it cost nine minutes of live camera footage during
	// testing on 2026-09-08.
	signal.Notify(sigs, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGQUIT)
	sig := <-sigs
	log.Printf("reostream: got %s, shutting down", sig)

	// Close RTSP before the streams stop. A reader still attached when the
	// camera sessions are released would otherwise be served from a stream
	// that is being torn down underneath it.
	if d.rtspSrv != nil {
		d.rtspSrv.Close()
	}

	// Shut the control server down in its own goroutine, not inline here.
	// http.Server.Shutdown blocks until active connections finish and does
	// not cancel their request contexts, so a long-lived connection on the
	// control listener (the log stream, or just a browser tab
	// left open on the page) would otherwise delay runShutdown's cancel()
	// below by up to its own timeout, and that cancel is what starts
	// releasing camera sessions. Running it concurrently means a slow
	// control-page client only delays the control listener's own shutdown,
	// never the start of camera session release.
	if d.controlSrv != nil {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), httpShutdownTimeout)
			defer cancel()
			d.controlSrv.Shutdown(ctx)
		}()
	}
	if d.onvifSrv != nil {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), httpShutdownTimeout)
			defer cancel()
			d.onvifSrv.Shutdown(ctx)
		}()
	}

	if err := runShutdown(d.cancelSup, d.runDone, d.httpSrv, runStopGrace, httpShutdownTimeout); err != nil {
		log.Printf("reostream: http shutdown: %v", err)
	}
}

// daemon holds everything startup assembles -- the resolved config, the
// supervisor, and every listener -- before main blocks on a shutdown
// signal. Factoring this out of main lets a test drive the real
// config-resolution-and-serve path (see firstrun_test.go) without main's
// signal handling, which stays untouched below.
type daemon struct {
	cfg        *config.Config
	sup        *supervisor.Supervisor
	rtspSrv    *rtsp.Server
	controlSrv *http.Server
	// onvifSrv is the ONVIF listener, nil when [onvif] is off.
	onvifSrv *http.Server
	// controlLn is the listener controlSrv is serving on, kept so a caller
	// can read the address actually bound. With a ":0" override that is the
	// only way to learn the port.
	controlLn net.Listener
	httpSrv   *http.Server
	supCtx    context.Context
	cancelSup context.CancelFunc
	runDone   <-chan error
	// firstRunMsg is the claim block a fresh install prints, empty once
	// claimed. Kept so a test can read the URL an operator is actually
	// told to open, which is the thing that has to track -control-listen.
	firstRunMsg string
}

// startup resolves the config -- including the no-config first-run path --
// builds the supervisor and every listener exactly as main always has, and
// starts them, returning before anything blocks on a shutdown signal. An
// error here is always fatal in main: a config that exists and fails to
// parse or validate, an explicit -config pointing at nothing, or a listener
// that fails to start.
// pageOptions is how the command line places the control page behind a
// proxy. See internal/control/basepath.go.
type pageOptions struct {
	basePath  string
	haIngress bool
}

func startup(configFlag, dataDir, listenOverride, rtspListenOverride, controlListenOverride, streamBase string, page pageOptions) (*daemon, error) {
	explicitConfig := configFlag != ""
	configPath := resolveConfigPath(dataDir, configFlag)

	// Tee, not redirect: stderr keeps everything it had, so docker logs and
	// journald are unaffected, and the page reads the same lines from
	// memory. Set up logging before deciding whether a config exists, so
	// the first-run message below reaches both.
	logs := control.NewLogBuffer(2000)
	log.SetOutput(io.MultiWriter(os.Stderr, logs))

	// supCtx is created here, ahead of everything else that needs to stop
	// when the daemon shuts down, so the first-run logging loop below can
	// use it instead of inventing its own lifecycle.
	supCtx, cancelSup := context.WithCancel(context.Background())

	// Every start, claimed or not: the claim itself works on a folder in
	// memory, and is only lost at the host's next restart (#46).
	if w := control.DataDirWarning(filepath.Dir(configPath)); w != "" {
		log.Printf("reostream: WARNING: %s", w)
	}

	var cfg *config.Config
	// firstRun defers the "not yet claimed" logging until after the control
	// server exists, because the message carries that server's one-time
	// claim token and there is nowhere else to get one from. Everything
	// else about this branch is unchanged.
	firstRun := false
	if _, statErr := os.Stat(configPath); errors.Is(statErr, fs.ErrNotExist) {
		if explicitConfig {
			// An explicit -config that names a file which is not there is
			// not a fresh install, it is a broken deployment -- an
			// unmounted volume, a typo'd flag during a migration, a bind
			// mount that has not attached yet. Only the *default* path
			// gets the first-run treatment; a caller that named a path
			// stays exactly as fatal as it always was, so a redeploy that
			// loses its config crash-loops loudly instead of quietly
			// coming up with an unauthenticated control page.
			cancelSup()
			return nil, fmt.Errorf("config: %s: %w", configPath, statErr)
		}
		// No config file at all, and nobody asked for one by name: this is
		// a fresh install, not an error. Start with an empty fleet and a
		// claimable control page instead of refusing to run, and keep
		// saying so until something claims it.
		cfg = &config.Config{
			Listen: defaultListen,
			Control: &config.ControlConfig{
				Listen:          defaultControlListen,
				AllowNoPassword: true,
			},
			RTSP: &config.RTSPConfig{Listen: defaultRTSPListen},
		}
		firstRun = true
	} else {
		// The file exists (or Stat failed for some other reason, in which
		// case Load below will surface it): load it normally. A file that
		// exists and fails to parse or validate stays fatal here -- unlike
		// an absent file, this is a config somebody wrote, and silently
		// ignoring it in favor of defaults is how a fleet quietly runs
		// unconfigured without anyone noticing.
		c, err := config.Load(configPath)
		if err != nil {
			cancelSup()
			return nil, err
		}
		cfg = c
	}

	listen := cfg.Listen
	if listenOverride != "" {
		listen = listenOverride
	}
	if listen == "" {
		listen = defaultListen
	}

	sup := supervisor.New(cfg.Cameras, stream.Run)
	srv := server.New(sup)
	srv.SetSupervisor(sup)

	// RTSP is constructed only when the config asks for it, which a fresh
	// install does. With no [rtsp] section nothing here runs and every
	// stream keeps a nil sink, which is what the HTTP output has always seen.
	// Raw frame feed at "/<name>.frames" on the streaming port, for the
	// same streams listed under rtsp.
	framesSrv := frames.New()
	// -rtsp-listen moves RTSP, or turns it on when the config has no
	// [rtsp] section, the same way -listen moves the streaming port.
	if rtspListenOverride != "" {
		if cfg.RTSP == nil {
			cfg.RTSP = &config.RTSPConfig{}
		}
		cfg.RTSP.Listen = rtspListenOverride
	}
	var rtspSrv *rtsp.Server
	// One login, from [rtsp], guards both video outputs; see
	// config.RTSPConfig. The control page's live tiles are not behind it:
	// they read the hubs in process through the page's own /stream/ mount,
	// which the control password already guards.
	streamUser, streamPass, streamLogin := cfg.RTSP.Credentials()
	if cfg.RTSP != nil {
		rtspSrv = rtsp.New(cfg.RTSP.Listen)
		if streamLogin {
			rtspSrv.RequireLogin(streamUser, streamPass)
		}
	}
	// The HomeKit manager, made below; set before sup.Run starts the
	// streams whose sinks pass it each camera's speaker answer.
	var hkm *homekit.Manager
	sup.AttachSinks(func(camera, st string, onRTSP bool) stream.FrameSink {
		path := rtsp.Path(camera, st)
		fs := framesSrv.Add(path)
		hs := homekitSpeaker{camera: camera, hk: &hkm}
		if rtspSrv == nil || !onRTSP {
			return multiSink{fs, hs}
		}
		rs := rtspSrv.Add(path)
		rs.SetTalker(cameraTalker{name: camera, sup: sup})
		// The camera's sound as Opus on <camera>_opus, for go2rtc's
		// WebRTC live view in place of an ffmpeg transcode, from main or
		// sub, whichever is served (main preferred; see Stream.OpusFeed).
		if st == "main" || st == "sub" {
			op := rtspSrv.AddOpus(rtsp.Path(camera, "opus"))
			// Only ever read live, so the talker's own voice coming
			// back is kept out of it (#64): during talk it plays the
			// camera's talk return, silenced where the speaker played
			// (talk.LiveReturn), or for a camera without one, the
			// stream's sound muted over the echo (talk.LiveMute).
			op.SetMute(func(pcm []int16, at time.Time) bool { return talk.LiveMute(camera, pcm, at) })
			op.SetTalkReturn(func() (<-chan []int16, func()) { return talk.LiveReturn(camera) })
			return multiSink{rs, fs, op.OpusFeed(st == "main"), hs}
		}
		// hold_picture (#13): a battery camera has its presence stream
		// for this instead.
		go rs.Hold(supCtx, func() bool {
			c, ok := sup.CameraConfig(camera)
			return ok && c.HoldPicture && !c.Sleeps
		})
		return multiSink{rs, fs, hs}
	})
	// Battery cameras' last pictures live next to the config, so a restart
	// keeps them.
	sup.SetStillDir(filepath.Join(filepath.Dir(configPath), "stills"))

	// A battery camera's presence stream: what a recorder reads instead of
	// the camera, so it can stay open around the clock. See internal/presence.
	if rtspSrv != nil {
		// Only a camera that sleeps: an always-on one serves its streams
		// like a wired camera, so a missing one is a plain "turn it on".
		rtspSrv.SetBattery(func(camera string) bool {
			h, ok := sup.Hub(camera + "/main")
			return ok && h.OnDemand()
		})
		// wake_on_rtsp: a reader of the presence stream wakes the camera.
		sup.AttachRTSPReaders(func(camera string) int {
			return rtspSrv.Readers(rtsp.Path(camera, "main"))
		})
		sup.AttachPresence(func(camera string, h *hub.Hub) stream.FrameSink {
			if p := presence.Lookup(camera); p != nil {
				return p
			}
			p := presence.New(camera, rtspSrv.Add(rtsp.Path(camera, "main")))
			presence.Register(p)
			if codec, es := h.Keyframe(); es != nil {
				p.SeedFrame(codec, es)
			}
			go p.Run(supCtx)
			return p
		})
	}
	if rtspSrv != nil {
		if err := rtspSrv.Start(); err != nil {
			cancelSup()
			return nil, err
		}
		log.Printf("reostream: rtsp listening on %s", cfg.RTSP.Listen)
	}

	// The control page is a separate listener from the streaming one. The
	// streaming port is open unless [rtsp] sets a login, because that is
	// what a recorder points at; this one holds camera credentials.
	var controlSrv *http.Server
	var controlLn net.Listener
	var claimToken string
	// The address the page will really be on. -control-listen has to be
	// resolved once, here, because three separate things need the same
	// answer: the listener, the log line, and the claim message a first
	// run prints. Reading cfg.Control.Listen in any of them sends an
	// operator who moved the port to a URL that answers nothing.
	controlListen := ""
	var ctl *control.Server
	if cfg.Control != nil {
		controlListen = cfg.Control.Listen
	}
	if controlListenOverride != "" {
		controlListen = controlListenOverride
	}
	if cfg.Control != nil && controlListen != "" {
		basePath := cfg.Control.BasePath
		if page.basePath != "" {
			basePath = page.basePath
		}
		c, err := control.New(control.Options{
			BasePath:        basePath,
			HAIngress:       page.haIngress,
			Password:        cfg.Control.Password,
			AllowNoPassword: cfg.Control.AllowNoPassword,
			Status:          srv,
			Logs:            logs,
			Hubs:            sup,
			StreamBase:      streamBase,
			ConfigPath:      configPath,
			Supervisor:      sup,
			Listen:          listen,
			RTSPListen:      rtspListenFor(cfg),
			ControlListen:   controlListen,
			Borrow:          stream.Borrow,
		})
		if err != nil {
			cancelSup()
			return nil, fmt.Errorf("control: %w", err)
		}
		ctl = c
		claimToken = ctl.ClaimToken()
		// Listen here rather than inside ListenAndServe, so the address the
		// kernel actually chose is knowable. With ":0" that is the only way
		// to find the port, which is what lets a test exercise this path
		// without binding the real 8562 on the machine running it.
		ln, lerr := net.Listen("tcp", controlListen)
		if lerr != nil {
			cancelSup()
			return nil, fmt.Errorf("control: listen on %s: %w", controlListen, lerr)
		}
		controlLn = ln
		controlSrv = &http.Server{Addr: controlListen, Handler: ctl.Handler(), ReadHeaderTimeout: headerTimeout}
		// RegisterOnShutdown runs at the start of Shutdown, before it waits
		// on active connections, which is exactly when a live log stream
		// needs to be released: Shutdown blocks on active connections
		// without canceling their request contexts, so a long-lived
		// stream needs its own signal to know to stop.
		controlSrv.RegisterOnShutdown(ctl.Close)
		go func() {
			log.Printf("reostream: control listening on %s", controlLn.Addr())
			if err := controlSrv.Serve(controlLn); err != nil && err != http.ErrServerClosed {
				log.Printf("reostream: control: %v", err)
			}
		}()
	}

	// ONVIF (docs/design/onvif-ptz.md): Frigate steers the PTZ cameras
	// through reostream. Opt-in with an [onvif] section; it drives the
	// cameras through the control server, so it needs that running.
	var onvifSrv *http.Server
	if cfg.ONVIF != nil {
		if ctl == nil {
			log.Printf("reostream: onvif: not started: it needs the control page ([control] listen)")
		} else {
			user, pass, _ := cfg.RTSP.Credentials()
			rtspHost := "0.0.0.0:8561"
			if cfg.RTSP != nil && cfg.RTSP.Listen != "" {
				rtspHost = cfg.RTSP.Listen
			}
			streamURL := func(camera string) string { return "rtsp://" + rtspHost + "/" + url.PathEscape(camera) }
			o := onvif.New(ctl.ONVIFBackend(streamURL), user, pass, cfg.ONVIFOpen())
			o.Version = control.Version()
			ln, err := net.Listen("tcp", cfg.ONVIF.ListenAddr())
			if err != nil {
				cancelSup()
				return nil, fmt.Errorf("onvif: listen on %s: %w", cfg.ONVIF.ListenAddr(), err)
			}
			onvifSrv = &http.Server{Handler: o.Handler(), ReadHeaderTimeout: headerTimeout}
			go func() {
				log.Printf("reostream: onvif listening on %s", ln.Addr())
				if err := onvifSrv.Serve(ln); err != nil && err != http.ErrServerClosed {
					log.Printf("reostream: onvif: %v", err)
				}
			}()
		}
	}

	// HomeKit (#32): wired cameras only, since every look from the Home app
	// would wake a battery camera. Cameras added on the page join at the
	// next start.
	// HomeKit (#32). The manager runs the bridge while the config has a
	// [homekit] section and follows the page's changes; it is there even
	// when the section is not, so turning it on needs no restart.
	hkOpts := homekit.ManagerOptions{
		Dir:     filepath.Join(filepath.Dir(configPath), "homekit"),
		Version: control.Version(),
		Subscribe: func(camera, st string) (<-chan []byte, func(), bool) {
			return framesSrv.Subscribe(rtsp.Path(camera, st))
		},
		// The Home app's talk button, through the RTSP back channel's
		// own path to the camera's speaker.
		Talk: func(ctx context.Context, camera string) (homekit.TalkSession, error) {
			return cameraTalker{name: camera, sup: sup}.Open(ctx)
		},
		TalkSound:  talk.Listen,
		TalkReturn: talk.LiveReturn,
	}
	if ctl != nil {
		hkOpts.Snap = ctl.Snap
	}
	hkm = homekit.NewManager(hkOpts)
	if ctl != nil {
		ctl.SetHomeKit(hkm)
	} else if err := hkm.Apply(cfg); err != nil {
		log.Printf("homekit: %v", err)
	}
	go func() {
		<-supCtx.Done()
		hkm.Stop()
	}()

	// After the control server, so the message can carry its claim token,
	// and before anything blocks: a fresh install must say what it is and
	// keep saying it until something claims it.
	firstRunMsg := ""
	if firstRun {
		// The bound address, not the requested one: with a ":0" port the
		// kernel chose it, and that is the only form an operator can open.
		shown := controlListen
		if controlLn != nil {
			shown = controlLn.Addr().String()
		}
		msg := firstRunMessage(configPath, shown, claimToken)
		firstRunMsg = msg
		printFirstRun(msg)
		if err := control.DataDirWritable(filepath.Dir(configPath)); err != nil {
			log.Printf("reostream: WARNING: the claim will fail: %v", err)
		}
		go firstRunLoop(supCtx, configPath, msg)
	}

	streamHandler := srv.Handler()
	httpSrv := &http.Server{Addr: listen, ReadHeaderTimeout: headerTimeout, Handler: server.RequireLogin(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if frames.Handles(r) {
			framesSrv.ServeHTTP(w, r)
			return
		}
		// A still asks the camera (and wakes a battery camera), so it is
		// only offered behind the [rtsp] login (#77).
		if control.HandlesStill(r) {
			control.StreamStill(ctl, streamLogin).ServeHTTP(w, r)
			return
		}
		streamHandler.ServeHTTP(w, r)
	}), streamUser, streamPass)}

	runDone := make(chan error, 1)
	go func() {
		runDone <- sup.Run(supCtx)
	}()

	go func() {
		log.Printf("reostream: listening on %s", listen)
		if err := httpSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Printf("reostream: http: %v", err)
		}
	}()

	return &daemon{
		firstRunMsg: firstRunMsg,
		cfg:         cfg,
		sup:         sup,
		rtspSrv:     rtspSrv,
		controlSrv:  controlSrv,
		onvifSrv:    onvifSrv,
		controlLn:   controlLn,
		httpSrv:     httpSrv,
		supCtx:      supCtx,
		cancelSup:   cancelSup,
		runDone:     runDone,
	}, nil
}

// firstRunMessage is the log block startup prints, and firstRunLoop
// repeats, while the daemon is running on a synthesized first-run config.
//
// It carries the one-time claim token, and the daemon's stderr is the ONLY
// place that token appears: it is never written to disk, never put in a
// response body or a URL, never returned in an error, and never teed into
// the log buffer the Logs page serves (see printFirstRun). That is the
// whole design --
// what the token proves is that whoever has it can read this daemon's
// logs, which is what controlling the deployment actually looks like,
// unlike a source address (see internal/control/claimtoken.go).
//
// The token is held in memory only, so restarting an install that has not
// been claimed yet prints a different one and the old one stops working.
// The message says so, because an operator who restarts the container
// while following these instructions would otherwise be typing a dead
// token at a screen that only tells them it is wrong.
func firstRunMessage(configPath, controlListen, token string) string {
	if token == "" {
		// No control page was started, so there is nothing to claim and no
		// token to print. The shipped daemon never reaches this -- the
		// synthesized first-run config always names a control listener --
		// but a config that names none must still say what it is doing.
		return fmt.Sprintf("reostream: no config at %s, serving no control page, not yet claimed", configPath)
	}
	return fmt.Sprintf(`reostream: not yet claimed. To claim this install, open
  %s
and enter this token:

      %s

(The token is only shown here and only until claimed.)
(It is held in memory only: restarting reostream before it is claimed
prints a new one, and this one stops working. No config yet at %s.)`,
		claimURL(controlListen), token, configPath)
}

// claimURL is the address that message tells an operator to open. A listen
// address is a bind address, not a hostname: 0.0.0.0 and :: mean "every
// interface on this machine", and printing either back as something to type
// into a browser would be sending somebody to an address that does not
// exist. Those become a literal <host> placeholder, which is honest -- only
// the operator knows which of this machine's addresses they can reach it on
// -- while the port, the part they could not guess, is exact.
func claimURL(controlListen string) string {
	host, port, err := net.SplitHostPort(controlListen)
	if err != nil {
		// Not a host:port at all. Say what was configured rather than
		// inventing a URL around it.
		return fmt.Sprintf("the control page (listening on %s), at /claim", controlListen)
	}
	switch host {
	case "", "0.0.0.0", "::", "[::]":
		host = "<host>"
	}
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	return fmt.Sprintf("http://%s:%s/claim", host, port)
}

// printFirstRun writes the first-run block to stderr DIRECTLY, bypassing
// the log package.
//
// log's output is a tee: stderr, and the in-memory buffer the Logs page
// serves to anyone the auth wrapper lets through. The block carries the
// claim token, and a secret that reaches that buffer is one HTTP route away
// from being readable. Today no route reaches it with a live token -- the
// claim screen 404s on a claimed install, so a token that is still unspent
// has nowhere to be used -- but that is a thin argument to leave a
// credential sitting in a buffer behind: an allow_no_password config
// appearing under a running first-run process flips the install to claimed,
// opens the gate and serves /logs with no credentials at all, while the
// token is still set, because only a successful claim clears it. Keeping
// the secret out of the buffer removes the need for the argument.
//
// Stderr still gets it, which is where `docker logs` and journald read
// from, and that is the whole delivery mechanism the token depends on.
func printFirstRun(msg string) {
	fmt.Fprintln(os.Stderr, msg)
}

// firstRunLoop repeats msg every firstRunLogInterval, loud
// enough that it turns up in `docker logs` without anyone going looking for
// it, until ctx is canceled (the daemon is shutting down) or configPath
// exists (something -- the setup page, or an operator by hand -- has
// written a config there). It re-Stats configPath on every tick rather than
// trusting the absence it saw at startup: an operator can use the open page
// to write a real config while this loop is still running, and the message
// must stop being true the moment that happens, not wait for a restart.
//
// This only silences the log. Making the claim real in the running process
// -- requiring the new password on every route, with no restart -- is the
// control page's own job, done where the claim is handled; see
// internal/control/claim.go. This loop just stops saying something that has
// stopped being true.
func firstRunLoop(ctx context.Context, configPath, msg string) {
	t := time.NewTicker(firstRunLogInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if firstRunClaimed(configPath) {
				return
			}
			printFirstRun(msg)
		}
	}
}

// firstRunClaimed reports whether configPath now exists -- meaning
// something has written a config since the daemon started on a synthesized
// one, so firstRunMessage is no longer true and firstRunLoop should stop
// repeating it.
func firstRunClaimed(configPath string) bool {
	_, err := os.Stat(configPath)
	return !errors.Is(err, fs.ErrNotExist)
}

// httpShutdownTimeout bounds http.Server.Shutdown itself, once the stream
// side has already stopped or been given up on.
const httpShutdownTimeout = 5 * time.Second

// httpShutdowner is the subset of *http.Server that runShutdown needs, so a
// test can substitute a fake and check the shutdown sequence without
// opening a real listener.
type httpShutdowner interface {
	Shutdown(ctx context.Context) error
}

// runShutdown performs the cancel-then-wait-then-shutdown sequence: cancel
// the supervisor's context, wait up to grace for it to actually finish, then
// shut down HTTP.
//
// This order is not incidental. Supervisor.Run does not return until every
// stream's stream-stop message has gone out, which is what releases each
// camera's session; shutting down HTTP before that, or not waiting for Run
// at all, buys nothing and risks leaving every camera in the fleet refusing
// its next connection for minutes. Getting this backwards, or skipping the
// wait, cost nine minutes of live camera footage during testing on
// 2026-09-08. Pulling it out of main into its own function is what lets
// that fact be checked by a test instead of only asserted in a comment.
func runShutdown(cancel context.CancelFunc, runDone <-chan error, srv httpShutdowner, grace, httpTimeout time.Duration) error {
	cancel()
	select {
	case <-runDone:
	case <-time.After(grace):
		log.Printf("reostream: streams did not all stop within %s, shutting down anyway", grace)
	}

	ctx, cancelShutdown := context.WithTimeout(context.Background(), httpTimeout)
	defer cancelShutdown()
	return srv.Shutdown(ctx)
}

// resolveConfigPath decides which config file main should try to load. An
// explicit -config override always wins: an existing deployment that
// already passes -config must keep working exactly as before, unchanged by
// any of this -- including staying fatal, not falling back to a fresh
// first-run config, when the named file is not there (see startup's use of
// explicitConfig, which is what actually keeps that promise; this function
// only chooses the path, not what happens when it is missing). Only when
// override is empty does a fresh install's convention apply,
// <data>/config.toml, so starting the container with just -data (or its
// default, /data) set is enough to find or create a config without anyone
// having to know the flag exists.
// containerData is the data directory every image and package of
// reostream passes or mounts. A var so a test can point it elsewhere.
var containerData = "/data"

// defaultDataDir is where config.toml lives when -data is not given. In the
// image, and in any setup that made the folder, that is /data as it always
// was. A plain binary on a desktop or server usually has no /data and no
// right to make one, so the claim failed to save there (#57); it gets
// reostream-data in the folder it was started from instead, absolute so the
// first-run message says exactly where.
func defaultDataDir() string {
	if fi, err := os.Stat(containerData); err == nil && fi.IsDir() {
		return containerData
	}
	if abs, err := filepath.Abs("reostream-data"); err == nil {
		return abs
	}
	return "reostream-data"
}

func resolveConfigPath(dataDir, override string) string {
	if override != "" {
		return override
	}
	return filepath.Join(dataDir, "config.toml")
}

// multiSink fans one stream's frames, and its connection events, to several
// sinks. Each must obey the FrameSink contract of not blocking.
type multiSink []stream.ConnectionSink

func (m multiSink) Frame(f baichuan.Frame) {
	for _, s := range m {
		s.Frame(f)
	}
}

func (m multiSink) SetSpeaker(has bool) {
	for _, s := range m {
		if ss, ok := s.(stream.SpeakerSink); ok {
			ss.SetSpeaker(has)
		}
	}
}

func (m multiSink) Connected() {
	for _, s := range m {
		s.Connected()
	}
}

// homekitSpeaker passes a stream connection's answer to whether its camera
// has a speaker on to the HomeKit bridge, which leaves the Home app's talk
// button off cameras with none (#67).
type homekitSpeaker struct {
	camera string
	hk     **homekit.Manager
}

func (h homekitSpeaker) Frame(baichuan.Frame) {}
func (h homekitSpeaker) Connected()           {}

func (h homekitSpeaker) SetSpeaker(has bool) {
	if m := *h.hk; m != nil {
		m.Speaker(h.camera, has)
	}
}

// cameraTalker opens talk sessions on one camera, looking its address and
// login up at the moment of talking so a camera edited on the page is
// reached where it now is.
type cameraTalker struct {
	name string
	sup  *supervisor.Supervisor
}

func (c cameraTalker) Open(ctx context.Context) (rtsp.TalkSession, error) {
	cfg, ok := c.sup.CameraConfig(c.name)
	if !ok {
		return nil, fmt.Errorf("camera %q is no longer configured", c.name)
	}
	sess, err := talk.Open(ctx, func(ctx context.Context) (*baichuan.Conn, error) {
		return baichuan.Dial(ctx, cfg.Address, baichuan.Options{
			Username: cfg.Username,
			Password: cfg.Password,
			Channel:  cfg.Channel,
			UID:      cfg.UID,
			// The camera sends nothing back during a talk session, and the
			// session pings rather than relying on traffic to stay up.
			IdleTimeout: 24 * time.Hour,
		})
	})
	if err != nil {
		return nil, err
	}
	sess.SetGain(c.sup.TalkGainDB(c.name))
	// Live players (the Home app's) play silence while this is open, so
	// the talker never hears themselves; see talk.Listen.
	sess.Share(c.name)
	return sess, nil
}

// rtspListenFor is the RTSP address a claim should write: the one RTSP is
// running on, -rtsp-listen included. Empty (RTSP off) lets the claim fall
// back to its default, which is what a fresh install runs anyway.
func rtspListenFor(cfg *config.Config) string {
	if cfg.RTSP == nil {
		return ""
	}
	return cfg.RTSP.Listen
}

// saveListenFlags is -save-listen. It runs after startup, so only addresses
// the daemon is already listening on are written. A fresh install has no
// file to update yet: claiming it writes the addresses (see claimConfigText).
func saveListenFlags(path, listen, rtspListen, controlListen string) {
	changed, err := control.SaveListenFlags(path, listen, rtspListen, controlListen)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		log.Printf("reostream: -save-listen: no config file yet; claiming this install will save the addresses")
	case err != nil:
		log.Printf("reostream: -save-listen: %v", err)
	case len(changed) == 0:
		log.Printf("reostream: -save-listen: %s already has these addresses", path)
	default:
		log.Printf("reostream: -save-listen: saved to %s: %s", path, strings.Join(changed, ", "))
	}
}
