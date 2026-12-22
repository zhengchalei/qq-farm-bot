// Package farm exposes the typed farm, shop, and bag RPCs, the land-state analyzer, and the
// self-farm automation loop for one connected gateway client. Every helper encodes a protobuf
// request, sends it through the client's serialized business lane, and decodes the reply into
// generated pb types so callers never touch raw buffers.
package farm

import (
	"fmt"

	"google.golang.org/protobuf/proto"

	"qqfarm/internal/gateway"
	"qqfarm/internal/pb"
)

// Gateway service names and protocol constants used by the farm domain.
const (
	PlantService        = "gamepb.plantpb.PlantService"
	ShopService         = "gamepb.shoppb.ShopService"
	ItemService         = "gamepb.itempb.ItemService"
	SeedShopID          = 2
	NormalFertilizerID  = 1011
	OrganicFertilizerID = 1012
)

// call marshals req (when non-nil), sends it through the business lane, and unmarshals the reply.
func call(c *gateway.Client, service, method string, req proto.Message, reply proto.Message) error {
	var body []byte
	if req != nil {
		var err error
		body, err = proto.Marshal(req)
		if err != nil {
			return fmt.Errorf("marshal %s: %w", method, err)
		}
	}
	replyBody, _, err := c.Request(service, method, body)
	if err != nil {
		return err
	}
	if reply != nil {
		if err := proto.Unmarshal(replyBody, reply); err != nil {
			return fmt.Errorf("decode %s reply: %w", method, err)
		}
	}
	return nil
}

// GetAllLands fetches all land records; hostGid 0 returns the player's own farm.
func GetAllLands(c *gateway.Client) (*pb.AllLandsReply, error) {
	reply := &pb.AllLandsReply{}
	if err := call(c, PlantService, "AllLands", &pb.AllLandsRequest{HostGid: 0}, reply); err != nil {
		return nil, err
	}
	return reply, nil
}

// Harvest harvests the given lands in one batch with is_all set like the one-click button.
func Harvest(c *gateway.Client, landIDs []int64) (*pb.HarvestReply, error) {
	req := &pb.HarvestRequest{LandIds: landIDs, HostGid: c.State().GID, IsAll: true}
	reply := &pb.HarvestReply{}
	if err := call(c, PlantService, "Harvest", req, reply); err != nil {
		return nil, err
	}
	return reply, nil
}

// Farming performs the one-click farming action (water, weed, pest) on the given lands.
func Farming(c *gateway.Client, landIDs []int64) (*pb.FarmingReply, error) {
	req := &pb.FarmingRequest{LandIds: landIDs, HostGid: c.State().GID}
	reply := &pb.FarmingReply{}
	if err := call(c, PlantService, "Farming", req, reply); err != nil {
		return nil, err
	}
	return reply, nil
}

// RemovePlant clears dead plants or harvest leftovers so the lands can be replanted.
func RemovePlant(c *gateway.Client, landIDs []int64) (*pb.RemovePlantReply, error) {
	req := &pb.RemovePlantRequest{LandIds: landIDs}
	reply := &pb.RemovePlantReply{}
	if err := call(c, PlantService, "RemovePlant", req, reply); err != nil {
		return nil, err
	}
	return reply, nil
}

// Plant plants one seed type on the given lands using the modern PlantItem list encoding.
func Plant(c *gateway.Client, seedID int64, landIDs []int64) (*pb.PlantReply, error) {
	req := &pb.PlantRequest{Items: []*pb.PlantItem{{SeedId: seedID, LandIds: landIDs}}}
	reply := &pb.PlantReply{}
	if err := call(c, PlantService, "Plant", req, reply); err != nil {
		return nil, err
	}
	return reply, nil
}

// Fertilize applies fertilizer to one land; the server rejects batched land ids.
func Fertilize(c *gateway.Client, landID, fertilizerID int64) (*pb.FertilizeReply, error) {
	req := &pb.FertilizeRequest{LandIds: []int64{landID}, FertilizerId: fertilizerID}
	reply := &pb.FertilizeReply{}
	if err := call(c, PlantService, "Fertilize", req, reply); err != nil {
		return nil, err
	}
	return reply, nil
}

// GetShopInfo returns the goods list of one shop; SeedShopID is the seed shop.
func GetShopInfo(c *gateway.Client, shopID int64) (*pb.ShopInfoReply, error) {
	reply := &pb.ShopInfoReply{}
	if err := call(c, ShopService, "ShopInfo", &pb.ShopInfoRequest{ShopId: shopID}, reply); err != nil {
		return nil, err
	}
	return reply, nil
}

// BuyGoods buys num units of a goods entry at the quoted unit price.
func BuyGoods(c *gateway.Client, goodsID, num, price int64) (*pb.BuyGoodsReply, error) {
	req := &pb.BuyGoodsRequest{GoodsId: goodsID, Num: num, Price: price}
	reply := &pb.BuyGoodsReply{}
	if err := call(c, ShopService, "BuyGoods", req, reply); err != nil {
		return nil, err
	}
	return reply, nil
}

// GetBag reads the player's item bag (seeds, fruits, fertilizers, currencies).
func GetBag(c *gateway.Client) (*pb.BagReply, error) {
	reply := &pb.BagReply{}
	if err := call(c, ItemService, "Bag", &pb.BagRequest{}, reply); err != nil {
		return nil, err
	}
	return reply, nil
}
