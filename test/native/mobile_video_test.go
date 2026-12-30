package native_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/luminyra/parley/internal/media"
	"github.com/luminyra/parley/internal/media/native"
	"github.com/luminyra/parley/internal/rtc"
)

// TestMobileManagedVideo verifies a native decoder's first-frame report at the node.
func TestMobileManagedVideo(t *testing.T) {
	chrome := os.Getenv("PARLEY_TEST_CHROME")
	apple := os.Getenv("PARLEY_TEST_APPLE") == "1"
	serial := os.Getenv("PARLEY_TEST_SERIAL")
	if chrome == "" || (!apple && serial == "") {
		t.Skip("requires Chromium and Mac Catalyst or the Android emulator fixture")
	}
	mux, web, client, sid := mobileVideoRoom(t)
	mux.HandleFunc("GET /camera", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		io.WriteString(w, `<!doctype html><script type="module">
 import {joinMeeting} from '/meeting.js';
 const meeting=await joinMeeting({ticket:await (await fetch('/host',{method:'POST'})).json()});
 await meeting.setSource('camera',true);
 </script>`)
	})
	observed := make(chan media.FirstMedia, 1)
	mux.HandleFunc("POST /observed", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
		defer cancel()
		tick := time.NewTicker(100 * time.Millisecond)
		defer tick.Stop()
		for {
			snap, err := client.Snapshot(ctx, media.Room{SessionID: sid})
			if err == nil {
				for _, p := range snap.Connections {
					if p.Identity != "member" {
						continue
					}
					for _, s := range p.Subscriptions {
						if s.Publisher == "host" && s.Source == "camera" && s.Connected && s.First != nil && s.First.Path == "direct" && s.First.ElapsedMS >= 0 && s.First.ElapsedMS <= 30000 {
							select {
							case observed <- *s.First:
							default:
							}
							w.WriteHeader(204)
							return
						}
					}
				}
			}
			select {
			case <-ctx.Done():
				http.Error(w, "no native first-frame report", 504)
				return
			case <-tick.C:
			}
		}
	})
	ctx, cancel := context.WithTimeout(t.Context(), 150*time.Second)
	defer cancel()
	browser := exec.CommandContext(ctx, chrome, "--headless", "--no-first-run", "--use-fake-device-for-media-stream", "--use-fake-ui-for-media-stream", "--user-data-dir="+chromeProfile(t), web.URL+"/camera")
	if err := browser.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { browser.Process.Kill(); browser.Wait() }()
	var receiver *exec.Cmd
	var passed string
	if apple {
		receiver = appleReceiver(ctx, "ManagedVideoTests", "TEST_RUNNER_PARLEY_VIDEO_TICKET="+web.URL+"/member")
		if os.Getenv("PARLEY_TEST_VIDEO_LAYERS") == "1" {
			receiver.Env = append(receiver.Env, "TEST_RUNNER_PARLEY_TEST_VIDEO_LAYERS=1")
		}
		passed = "✔ Test 受管会议收到浏览器画面"
	} else {
		receiver = androidVideoClient(t, ctx, web.URL, serial, "ManagedVideoTest", "member")
		passed = "OK (1 test)"
	}
	out, err := receiver.CombinedOutput()
	if err != nil || !strings.Contains(string(out), passed) {
		t.Fatalf("native receiver (%v): %s", err, out)
	}
	select {
	case first := <-observed:
		t.Logf("native camera first frame: %d ms, %s", first.ElapsedMS, first.Path)
	default:
		t.Fatal("missing node observation")
	}
}

func mobileVideoRoom(t *testing.T) (*http.ServeMux, *httptest.Server, *native.Client, string) {
	t.Helper()
	mux := http.NewServeMux()
	web := httptest.NewServer(mux)
	t.Cleanup(web.Close)
	key, sid := uuid.NewString(), uuid.NewString()
	node, err := rtc.New("ws"+strings.TrimPrefix(web.URL, "http")+rtc.ManagedSignalPath, key)
	if err != nil {
		t.Fatal(err)
	}
	mux.Handle("/", node.Public())
	admin := httptest.NewServer(node.Admin())
	t.Cleanup(admin.Close)
	client, err := native.New(admin.URL, key)
	if err != nil {
		t.Fatal(err)
	}
	for _, role := range []string{"host", "member"} {
		mux.HandleFunc("POST /"+role, func(w http.ResponseWriter, r *http.Request) {
			ticket, err := client.Issue(r.Context(), media.Join{SessionID: sid, Capacity: 2, Identity: role, Name: role, Role: role, Policy: media.PolicyVideo, Microphone: true, ScreenShare: true, Generation: 1})
			if err != nil {
				http.Error(w, "ticket failed", 503)
				return
			}
			json.NewEncoder(w).Encode(ticket)
		})
	}
	return mux, web, client, sid
}

func androidVideoClient(t *testing.T, ctx context.Context, base, serial, suite, role string) *exec.Cmd {
	t.Helper()
	addr, _ := url.Parse(base)
	port := "tcp:" + addr.Port()
	adb := os.Getenv("PARLEY_TEST_ADB")
	if out, err := exec.CommandContext(ctx, adb, "-s", serial, "reverse", port, port).CombinedOutput(); err != nil {
		t.Fatalf("adb reverse: %v %s", err, out)
	}
	t.Cleanup(func() { _ = exec.Command(adb, "-s", serial, "reverse", "--remove", port).Run() })
	return exec.CommandContext(ctx, adb, "-s", serial, "shell", "am", "instrument", "-w", "-e", "class", "dev.luminyra.parley.voice."+suite, "-e", "tickets", base+"/"+role, "dev.luminyra.parley.voice.test/androidx.test.runner.AndroidJUnitRunner")
}

// TestMobilePublishesVideo checks the native encoder, node routing and Chromium decoder together.
func TestMobilePublishesVideo(t *testing.T) {
	chrome := os.Getenv("PARLEY_TEST_CHROME")
	apple, serial := os.Getenv("PARLEY_TEST_APPLE") == "1", os.Getenv("PARLEY_TEST_SERIAL")
	if chrome == "" || (!apple && serial == "") {
		t.Skip("requires Chromium and Catalyst or the Android emulator fixture")
	}
	mux, web, _, _ := mobileVideoRoom(t)
	decoded := map[string]chan struct{}{"camera": make(chan struct{}, 1), "screen": make(chan struct{}, 1)}
	mux.HandleFunc("POST /decoded/{source}", func(w http.ResponseWriter, r *http.Request) {
		ch, ok := decoded[r.PathValue("source")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		select {
		case ch <- struct{}{}:
		default:
		}
		w.WriteHeader(204)
	})
	mux.HandleFunc("POST /await/{source}", func(w http.ResponseWriter, r *http.Request) {
		ch, ok := decoded[r.PathValue("source")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		select {
		case <-ch:
			w.WriteHeader(204)
		case <-r.Context().Done():
		case <-time.After(30 * time.Second):
			http.Error(w, "no decoded layer pair", 504)
		}
	})
	mux.HandleFunc("POST /progress", func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(io.LimitReader(r.Body, 256))
		t.Logf("viewer: %s", b)
		w.WriteHeader(204)
	})
	mux.HandleFunc("GET /viewer", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		io.WriteString(w, `<!doctype html><body><script type="module">
 import {joinMeeting} from '/meeting.js';
 const active=new Map(), progress=s=>fetch("/progress",{method:"POST",body:s});
 addEventListener("error",e=>progress(e.message)); addEventListener("unhandledrejection",e=>progress(String(e.reason)));
 const meeting=await joinMeeting({ticket:await (await fetch('/member',{method:'POST'})).json(),autoSubscribe:false,
 onError:err=>progress(String(err)),onParticipants(list){ for(const t of list.find(p=>p.identity==='host')?.tracks??[]) {
   progress(t.source+' layers='+JSON.stringify(t.layers));
   if(active.has(t.id)||!t.layers?.includes('low')||!t.layers.includes('high'))continue;
   active.set(t.id,{step:0}); meeting.setSubscription(t.id,true);
 }},
 onTrack({id,source,stream}){
   const item=active.get(id); if(!item)return;
   item.video?.remove(); item.video=null; if(!stream)return;
   const video=document.createElement('video'); video.muted=true; video.autoplay=true; document.body.append(video); video.srcObject=stream; item.video=video;
   function check(_,frame){
     if(item.video!==video||item.step>=3)return;
     const low=item.step===1; if (item.last!==frame.width){ item.last=frame.width; progress(source+' step='+item.step+' '+frame.width+'x'+frame.height) }
     if(frame.width===(low?320:640) && frame.height===(low?180:360)) {
       item.step++;
       if(item.step===3) { fetch('/decoded/'+source,{method:'POST'}); return }
       meeting.setVideoLayer(id,item.step===1?'low':'high'); return;
     }
     video.requestVideoFrameCallback(check);
   }
   video.requestVideoFrameCallback(check);
 }});
 </script>`)
	})
	ctx, cancel := context.WithTimeout(t.Context(), 150*time.Second)
	defer cancel()
	browser := exec.CommandContext(ctx, chrome, "--headless", "--no-first-run", "--autoplay-policy=no-user-gesture-required", "--user-data-dir="+chromeProfile(t), web.URL+"/viewer")
	if err := browser.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { browser.Process.Kill(); browser.Wait() }()
	var publisher *exec.Cmd
	passed := "OK (1 test)"
	if apple {
		publisher = appleReceiver(ctx, "ManagedPublishTests", "TEST_RUNNER_PARLEY_PUBLISH_TICKET="+web.URL+"/host")
		passed = "✔ Test 浏览器收到原生双层视频"
	} else {
		publisher = androidVideoClient(t, ctx, web.URL, serial, "ManagedPublishTest", "host")
	}
	if out, err := publisher.CombinedOutput(); err != nil || !strings.Contains(string(out), passed) {
		t.Fatalf("native publisher (%v): %s", err, out)
	}
	t.Log("Chromium decoded native camera and screen, each at 640x360 → 320x180 → 640x360")
}
