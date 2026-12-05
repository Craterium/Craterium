package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
)

var errNoReport = errors.New("no packets.json")

// ids are the packet ids of one release; the field tag names the packet as
// "state/direction/name" in Mojang's packets.json.
type ids struct {
	// login
	LoginOK  int `p:"login/clientbound/login_finished|game_profile"`
	LoginAck int `p:"login/serverbound/login_acknowledged"`
	// configuration
	Disconnect   int `p:"configuration/clientbound/disconnect"`
	KeepAlive    int `p:"configuration/clientbound/keep_alive"`
	KeepAliveAck int `p:"configuration/serverbound/keep_alive"`
	Ping         int `p:"configuration/clientbound/ping"`
	Pong         int `p:"configuration/serverbound/pong"`
	Transfer     int `p:"configuration/clientbound/transfer"`
	ShowDialog   int `p:"configuration/clientbound/show_dialog?"`
	ClearDialog  int `p:"configuration/clientbound/clear_dialog?"`
	KnownPacks   int `p:"configuration/clientbound/select_known_packs"`
	KnownPacksSB int `p:"configuration/serverbound/select_known_packs"`
	RegistryData int `p:"configuration/clientbound/registry_data"`
	Tags         int `p:"configuration/clientbound/update_tags"`
	Features     int `p:"configuration/clientbound/update_enabled_features"`
	Finish       int `p:"configuration/clientbound/finish_configuration"`
	FinishAck    int `p:"configuration/serverbound/finish_configuration"`
	// play
	PlayLogin        int `p:"play/clientbound/login"`
	PlayGameEvent    int `p:"play/clientbound/game_event"`
	PlayPosition     int `p:"play/clientbound/player_position"`
	PlayTitle        int `p:"play/clientbound/set_title_text"`
	PlaySubtitle     int `p:"play/clientbound/set_subtitle_text"`
	PlayTitleTimes   int `p:"play/clientbound/set_titles_animation"`
	PlayActionBar    int `p:"play/clientbound/set_action_bar_text"`
	PlayKeepAlive    int `p:"play/clientbound/keep_alive"`
	PlayKeepAliveAck int `p:"play/serverbound/keep_alive"`
	PlayTransfer     int `p:"play/clientbound/transfer"`
	PlayDisconnect   int `p:"play/clientbound/disconnect"`
	PlayTeleportAck  int `p:"play/serverbound/accept_teleportation"`
	PlaySystemChat   int `p:"play/clientbound/system_chat"`
	PlayTabList      int `p:"play/clientbound/tab_list"`
	// the room/custom limbo worlds (chunks around the player)
	PlayChunk       int `p:"play/clientbound/level_chunk_with_light"`
	PlayChunkCenter int `p:"play/clientbound/set_chunk_cache_center"`
	PlayBatchStart  int `p:"play/clientbound/chunk_batch_start"`
	PlayBatchEnd    int `p:"play/clientbound/chunk_batch_finished"`
}

// ids766 is 1.20.5/1.20.6, whose data generator has no packet report. From
// PrismarineJS minecraft-data 3.119.0, which matches Mojang's reports for every
// release both cover.
var ids766 = ids{
	LoginOK: 0x02, LoginAck: 0x03,
	Disconnect: 0x02, KeepAlive: 0x04, KeepAliveAck: 0x04, Ping: 0x05, Pong: 0x05, Transfer: 0x0B, ShowDialog: -1, ClearDialog: -1,
	KnownPacks: 0x0E, KnownPacksSB: 0x07, RegistryData: 0x07, Tags: 0x0D, Features: 0x0C, Finish: 0x03, FinishAck: 0x03,
	PlayLogin: 43, PlayGameEvent: 34, PlayPosition: 64, PlayTitle: 101, PlaySubtitle: 99, PlayTitleTimes: 102, PlayActionBar: 76,
	PlayKeepAlive: 38, PlayKeepAliveAck: 24, PlayTransfer: 115, PlayDisconnect: 29, PlayTeleportAck: 0, PlaySystemChat: 108, PlayTabList: 109,
	// map_chunk 0x27, update_view_position 0x54, chunk_batch_start 0x0D, chunk_batch_finished 0x0C
	PlayChunk: 39, PlayChunkCenter: 84, PlayBatchStart: 13, PlayBatchEnd: 12,
}

func reportIDs(report string) (ids, error) {
	var x ids
	b, err := os.ReadFile(report)
	if errors.Is(err, os.ErrNotExist) {
		return x, errNoReport
	} else if err != nil {
		return x, err
	}
	var pk map[string]map[string]map[string]struct {
		ID int `json:"protocol_id"`
	}
	if err := json.Unmarshal(b, &pk); err != nil {
		return x, err
	}
	v := reflect.ValueOf(&x).Elem()
	for i := 0; i < v.NumField(); i++ {
		tag := v.Type().Field(i).Tag.Get("p")
		parts := strings.SplitN(tag, "/", 3)
		state, dir, names := parts[0], parts[1], parts[2]
		optional := names[len(names)-1] == '?'
		if optional {
			names = names[:len(names)-1]
		}
		id, found := -1, false
		for _, n := range strings.Split(names, "|") {
			if p, ok := pk[state][dir]["minecraft:"+n]; ok {
				id, found = p.ID, true
				break
			}
		}
		if !found && !optional {
			return x, fmt.Errorf("no %s packet", tag)
		}
		v.Field(i).SetInt(int64(id))
	}
	// the limbo relies on these never moving
	if pk["login"]["clientbound"]["minecraft:login_disconnect"].ID != 0 || pk["login"]["serverbound"]["minecraft:hello"].ID != 0 {
		return x, errors.New("login hello/disconnect moved away from 0x00")
	}
	if pk["login"]["clientbound"]["minecraft:hello"].ID != 1 || pk["login"]["serverbound"]["minecraft:key"].ID != 1 {
		return x, errors.New("login encryption packets moved away from 0x01")
	}
	return x, nil
}
