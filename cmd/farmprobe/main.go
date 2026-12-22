// Command farmprobe is a read-only diagnostic client for the farm gateway.
// It logs in with a supplied code and can either hold the connection for a while (optionally
// disabling the heartbeat and/or ACE loops) and then issue one AllLands probe, or immediately
// probe the QQ friend discovery path (InteractRecords -> GetGameFriends -> Enter/Leave).
package main

import (
	"context"
	"encoding/hex"
	"flag"
	"fmt"
	"log"
	"os"
	"strings"
	"time"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	"qqfarm/internal/farm"
	"qqfarm/internal/gateway"
	"qqfarm/internal/logx"
	"qqfarm/internal/napcat"
	"qqfarm/internal/pb"
	"qqfarm/internal/tsdk"
)

// previewText renders a friend's roster preview counters.
func previewText(p *pb.Plant) string {
	if p == nil {
		return "preview=nil"
	}
	return fmt.Sprintf("steal=%d dry=%d weed=%d insect=%d", p.StealPlantNum, p.DryNum, p.WeedNum, p.InsectNum)
}

// fmtUnix renders a unix-seconds timestamp in local time for readable activity windows.
func fmtUnix(sec int64) string {
	if sec <= 0 {
		return "-"
	}
	return time.Unix(sec, 0).Format("01-02 15:04")
}

// printActivityNode recursively prints one activity node and the payload blocks it carries.
func printActivityNode(node *pb.ActivityNode, depth int) {
	if node == nil || node.Activity == nil {
		return
	}
	a := node.Activity
	pad := ""
	for i := 0; i < depth; i++ {
		pad += "  "
	}
	payload := a.Payload
	if len(payload) > 60 {
		payload = payload[:60] + "…"
	}
	blocks := []string{}
	if node.SweetPotato != nil {
		blocks = append(blocks, fmt.Sprintf("sweet_potato(claims=%v)", node.SweetPotato.Claims))
	}
	if node.StarRecord != nil {
		blocks = append(blocks, "star_record")
	}
	if node.RandomShop != nil {
		blocks = append(blocks, "random_shop")
	}
	if node.ExchangeShop != nil {
		blocks = append(blocks, "exchange_shop")
	}
	if node.DrawInfo != nil {
		blocks = append(blocks, "draw")
	}
	if node.WeatherTasks != nil {
		blocks = append(blocks, "weather_tasks")
	}
	if node.CharityFlower != nil {
		blocks = append(blocks, "charity_flower")
	}
	if node.PetDiary != nil {
		blocks = append(blocks, "pet_diary")
	}
	if node.WishSign != nil {
		blocks = append(blocks, "wish_sign")
	}
	if node.ShareReward != nil {
		blocks = append(blocks, "share_reward")
	}
	if node.QixiBridge != nil {
		blocks = append(blocks, "qixi_bridge")
	}
	if node.QixiGift != nil {
		blocks = append(blocks, "qixi_gift")
	}
	fmt.Printf("%sid=%d parent=%d type=%d title=%q uid/payload=%q vis=%v status=%d enabled=%v start=%s end=%s %s\n",
		pad, a.Id, a.ParentId, a.Type, a.Title, payload, a.Visible, a.Status, a.Enabled, fmtUnix(a.StartTime), fmtUnix(a.EndTime), strings.Join(blocks, ","))
	for _, child := range node.Children {
		printActivityNode(child, depth+1)
	}
}

// scanRPCs probes the pet-travel service methods discovered from the official client bundle
// and dumps full reply bytes so the travel request/response fields can be mapped.
func scanRPCs(client *gateway.Client) {
	const svc = "gamepb.travelpb.TravelService"
	methods := []string{
		"GetTravelInfo", "GetMap", "GetTravelRedDot", "GetCardBook", "GetCardInbox", "GetCards",
		"GetInviteInfo", "GetTravelLevelBonus", "GetCardCopies", "GetCardBookRedDot",
		"ClaimInitialItem", "PlaceItem", "StartTravel", "ClaimSettle", "ClaimLetter",
		"SendInvite", "ClaimCardGift", "MarkRedDot", "MarkInviteViewed", "WithdrawItem",
	}
	for _, method := range methods {
		reply, meta, err := client.Request(svc, method, nil)
		if err != nil {
			msg := err.Error()
			if strings.Contains(msg, "1020002") {
				fmt.Printf("MISS %s\n", method)
			} else {
				fmt.Printf("HIT-ERR %s -> %s\n", method, msg)
			}
			continue
		}
		code := int64(0)
		if meta != nil {
			code = meta.ErrorCode
		}
		head := hex.EncodeToString(reply)
		if len(head) > 4000 {
			head = head[:4000] + "…"
		}
		fmt.Printf("HIT-OK %s code=%d len=%d hex=%s\n", method, code, len(reply), head)
	}
}

// dumpNodeRaw prints payload text and unknown wire bytes for one activity node tree.
func dumpNodeRaw(node *pb.ActivityNode, depth int) {
	if node == nil {
		return
	}
	pad := strings.Repeat("  ", depth)
	if a := node.GetActivity(); a != nil {
		fmt.Printf("%snode id=%d type=%d title=%q payload=%s\n", pad, a.GetId(), a.GetType(), a.GetTitle(), a.GetPayload())
	}
	if unknown := node.ProtoReflect().GetUnknown(); len(unknown) > 0 {
		fmt.Printf("%snode-unknown=%s\n", pad, hex.EncodeToString(unknown))
	}
	for _, child := range node.GetChildren() {
		dumpNodeRaw(child, depth+1)
	}
}

// runActivityProbe lists active activities and optionally prints one activity group as JSON.
func runActivityProbe(client *gateway.Client, groupID int64) {
	body, _ := proto.Marshal(&pb.ListRequest{GameSceneId: 1})
	replyBody, _, err := client.Request("gamepb.activitypb.ActivityService", "List", body)
	if err != nil {
		fmt.Println("ActivityService.List error:", err)
		return
	}
	var reply pb.ListReply
	if err := proto.Unmarshal(replyBody, &reply); err != nil {
		fmt.Println("ActivityService.List decode error:", err)
		return
	}
	fmt.Printf("== ActivityService.List groups=%d windows=%d ==\n", len(reply.Groups), len(reply.ActivityWindows))
	for _, w := range reply.ActivityWindows {
		fmt.Printf("  window id=%d name=%q begin=%s end=%s\n", w.Id, w.Name, fmtUnix(w.BeginTime), fmtUnix(w.EndTime))
	}
	for _, g := range reply.Groups {
		printActivityNode(g, 1)
	}
	if groupID > 0 {
		gb, _ := proto.Marshal(&pb.GetGroupRequest{Id: groupID})
		gbReply, _, gerr := client.Request("gamepb.activitypb.ActivityService", "GetGroup", gb)
		if gerr != nil {
			fmt.Println("GetGroup error:", gerr)
			return
		}
		var group pb.GetGroupReply
		if err := proto.Unmarshal(gbReply, &group); err != nil {
			fmt.Println("GetGroup decode error:", err)
			return
		}
		js, _ := protojson.MarshalOptions{EmitUnpopulated: false}.Marshal(&group)
		if len(js) > 12000 {
			js = js[:12000]
		}
		fmt.Printf("== GetGroup(%d) ==\n%s\n", groupID, string(js))
		fmt.Printf("== GetGroup(%d) raw ==\n", groupID)
		dumpNodeRaw(group.GetGroup(), 0)
	}
}

// runFriendProbe exercises InteractRecords, GetGameFriends and an optional Enter/Leave visit.
func runFriendProbe(client *gateway.Client, visit bool) {
	myGid := client.State().GID
	fmt.Println("== InteractRecords ==")
	interactBody, _, interactErr := client.Request("gamepb.interactpb.InteractService", "InteractRecords", nil)
	var interact pb.InteractRecordsReply
	gidSet := map[int64]bool{}
	if interactErr != nil {
		fmt.Println("interact error:", interactErr)
	} else if err := proto.Unmarshal(interactBody, &interact); err != nil {
		fmt.Println("interact decode error:", err)
	} else {
		fmt.Printf("records=%d\n", len(interact.Records))
		for i, rec := range interact.Records {
			if rec == nil {
				continue
			}
			if i < 12 {
				fmt.Printf("  visitor=%d nick=%q action=%d crop=%d times=%d level=%d\n", rec.VisitorGid, rec.Nick, rec.ActionType, rec.CropId, rec.Times, rec.Level)
			}
			if rec.VisitorGid > 0 && rec.VisitorGid != myGid {
				gidSet[rec.VisitorGid] = true
			}
		}
	}
	gids := make([]int64, 0, len(gidSet))
	for gid := range gidSet {
		gids = append(gids, gid)
	}
	fmt.Printf("visitor gids=%v\n", gids)
	if len(gids) == 0 {
		return
	}
	fmt.Println("== GetGameFriends ==")
	gfReq, _ := proto.Marshal(&pb.GetGameFriendsRequest{Gids: gids, SyncFlag: 1})
	gfBody, _, gfErr := client.Request("gamepb.friendpb.FriendService", "GetGameFriends", gfReq)
	if gfErr != nil {
		fmt.Println("GetGameFriends error:", gfErr)
		return
	}
	var reply pb.GetAllReply
	if err := proto.Unmarshal(gfBody, &reply); err != nil {
		fmt.Println("GetGameFriends decode error:", err)
		return
	}
	fmt.Printf("friends=%d\n", len(reply.GameFriends))
	var candidate *pb.GameFriend
	for i, f := range reply.GameFriends {
		if f == nil {
			continue
		}
		if i < 20 {
			name := f.Remark
			if name == "" {
				name = f.Name
			}
			fmt.Printf("  gid=%d name=%q level=%d %s\n", f.Gid, name, f.Level, previewText(f.Plant))
		}
		if candidate == nil && f.Gid != myGid && f.Plant != nil && (f.Plant.StealPlantNum > 0 || f.Plant.DryNum > 0 || f.Plant.WeedNum > 0 || f.Plant.InsectNum > 0) {
			candidate = f
		}
	}
	if candidate == nil || !visit {
		return
	}
	fmt.Printf("== Enter friend gid=%d ==\n", candidate.Gid)
	enter, err := farm.EnterFriendFarm(client, candidate.Gid)
	if err != nil {
		fmt.Println("enter error:", err)
		return
	}
	defer farm.LeaveFriendFarm(client, candidate.Gid)
	analysis := farm.AnalyzeFriendLands(enter.Lands, client.ServerNowSec(), client.State().GID)
	fmt.Printf("lands=%d basic=%q stealable=%v water=%v weed=%v bug=%v\n", len(enter.Lands), enter.Basic.GetName(), analysis.Stealable, analysis.NeedWater, analysis.NeedWeed, analysis.NeedBug)
	time.Sleep(500 * time.Millisecond)
	fmt.Println("== Leave done ==")
}

func main() {
	code := flag.String("code", os.Getenv("FARM_CODE"), "farm gateway login code")
	tsdkPath := flag.String("tsdk", "/opt/qq-farm/assets/tsdk.wasm", "path to tsdk.wasm")
	dataDir := flag.String("data", "/tmp/farmprobe-data", "temporary TSDK data dir")
	mode := flag.String("mode", "hold", "hold | friends | activities | rpcscan")
	hold := flag.Int("hold", 40, "seconds to hold the connection before the final AllLands probe")
	ace := flag.Bool("ace", true, "enable the ACE loop")
	heartbeat := flag.Bool("heartbeat", true, "enable the heartbeat loop")
	preRPC := flag.Bool("pre-rpc", false, "issue one AllLands request right after login (consumes the TSDK init token)")
	visit := flag.Bool("visit", true, "visit the first friend with preview work in friends mode")
	groupID := flag.Int64("group", 0, "activity group id to dump as JSON in activities mode")
	flag.Parse()
	if *mode == "napcat" {
		// Probe the NapCat client helpers using the process environment (run inside the bot image).
		nc := napcat.New(logx.New("napcat"), nil, napcat.Config{})
		fmt.Printf("capability: %+v\n", nc.Capability())
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		loggedOut, err := nc.EnsureLoggedOut(ctx)
		fmt.Printf("EnsureLoggedOut -> loggedOut=%v err=%v\n", loggedOut, err)
		return
	}
	if *code == "" {
		log.Fatal("missing --code")
	}
	rt := tsdk.New(tsdk.Config{
		WasmPath: *tsdkPath, Version: "v3.9.0.1793764291",
		SHA256: "253033edbfa7bde60de71f198d207cc862b0db479ab843ec61099e1f24360165",
		AppID:  "1112386029", GameID: 3167, AppKey: "0", DataDir: *dataDir,
		Logger: logx.New("tsdk"), DisableNetworkReports: true,
	})
	defer rt.Destroy()
	cfg := gateway.Config{Logger: logx.New("network"), DisableAce: !*ace, DisableHeartbeat: !*heartbeat}
	client := gateway.NewClient(cfg, rt)
	started := time.Now()
	if err := client.Connect(*code); err != nil {
		log.Fatalf("connect: %v", err)
	}
	defer client.Close("probe done")
	if *mode == "friends" {
		runFriendProbe(client, *visit)
		return
	}
	if *mode == "activities" {
		runActivityProbe(client, *groupID)
		return
	}
	if *mode == "rpcscan" {
		scanRPCs(client)
		return
	}
	if *preRPC {
		if reply, err := farm.GetAllLands(client); err != nil {
			fmt.Println("pre-rpc AllLands failed:", err)
		} else {
			fmt.Printf("pre-rpc AllLands ok: lands=%d\n", len(reply.Lands))
		}
	}
	fmt.Printf("connected; holding %ds (ace=%v heartbeat=%v)\n", *hold, *ace, *heartbeat)
	for elapsed := 0; elapsed < *hold; elapsed += 5 {
		time.Sleep(5 * time.Second)
		fmt.Printf("  t=%ds connected=%v\n", int(time.Since(started).Seconds()), client.IsConnected())
	}
	probeStart := time.Now()
	reply, err := farm.GetAllLands(client)
	if err != nil {
		fmt.Printf("FINAL PROBE FAILED after %v: %v\n", time.Since(probeStart).Round(time.Millisecond), err)
		return
	}
	fmt.Printf("FINAL PROBE OK after %v: lands=%d\n", time.Since(probeStart).Round(time.Millisecond), len(reply.Lands))
}
