// Play-phase packet builders and the joinPlay sequence: parks a joining
// player inside a synthetic minecraft:the_end void while their real server
// wakes. Every field layout below is traced to a schema, not memory — see
// each function's doc comment for its source. Two authoritative sources were
// used throughout:
//
//   - PrismarineJS/minecraft-data protocol.json, cached (task-E4 setup) at
//     limbogen-cache/protocol-<mcVersion>.json for every supported protocol
//     (766..774). Field names/order/types below cite the exact JSON path,
//     e.g. "play.toClient.types.packet_login".
//   - PrismarineJS/prismarine-chunk source (fetched via `gh api` from
//     PrismarineJS/prismarine-chunk@master), for the chunk-section /
//     paletted-container byte layout that protocol.json only describes as an
//     opaque "buffer" — cited per function below.
package limbo

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"math"

	"mchost/internal/limbo/gen"
	"mchost/internal/limbo/nbt"
	"mchost/internal/protocol"
)

// Fixed play-phase constants (spec 2026-07-14 / task-E4-brief.md): the
// synthetic limbo world is always minecraft:the_end (a small void dimension,
// no real chunk generation to fake), a single 16-section chunk at (0,0)
// wide enough to stand on, gamemode spectator (no fall damage/hunger/hearts
// while parked), spawn mid-block above the void floor.
const (
	limboDimensionName = "minecraft:the_end"
	limboViewDistance  = 2
	limboSimDistance   = 2
	limboSpawnX        = 0.5
	limboSpawnY        = 64.0
	limboSpawnZ        = 0.5

	// limboSectionCount: minecraft:the_end's height is 256 blocks, min_y 0
	// (limbogen-cache/the_end-1.21.4.json; confirmed byte-identical across
	// every cached mcmeta tag 1.20.6-data..1.21.11-data — task-E4-report.md),
	// so a full column is height/16 = 16 sections.
	limboSectionCount = 256 / 16

	bossBarTitle = "Starting server…"

	// Boss Bar action ids (GeyserMC/MCProtocolLib's BossBarAction.java enum
	// order — see bossBarUpdate's doc below). Hoisted to package level (not
	// local to bossBarUpdate) so session.go's wait loop can build Update
	// Health / Update Title bodies through the same builder without
	// duplicating the enum's magic numbers.
	bossBarActionUpdateHealth = 2
	bossBarActionUpdateTitle  = 3
)

// joinPlay drives the Play-state sequence that parks conn's client in the
// synthetic limbo dimension: PlayLogin (spawns them into minecraft:the_end,
// spectator) -> Game Event 13 (vanilla's own "start waiting for level
// chunks" signal, sent before any chunk data so the client doesn't consider
// the join stalled) -> Set Chunk Center -> one empty Chunk Data packet at
// (0,0) so there is terrain to stand on -> Synchronize Player Position
// (spawns them mid-block, so there is no falling-into-the-void frame) ->
// Title/Subtitle explaining what is happening -> a Boss Bar (E5 wires up its
// health/title updates as the real server boots). Every send goes through
// s.sendPacket (single conn.Write — see session.go's doc comment on why
// net.Pipe requires that).
func (s *session) joinPlay() error {
	proto := s.hs.ProtocolVersion
	if err := s.sendPacket(s.ids.PlayLogin, s.playLoginBody()); err != nil {
		return fmt.Errorf("joinPlay: play login: %w", err)
	}
	if err := s.sendPacket(s.ids.PlayGameEvent, gameEventBody()); err != nil {
		return fmt.Errorf("joinPlay: game event: %w", err)
	}
	if err := s.sendPacket(s.ids.PlayChunkCenter, chunkCenterBody()); err != nil {
		return fmt.Errorf("joinPlay: chunk center: %w", err)
	}
	if err := s.sendPacket(s.ids.PlayChunkData, emptyChunkBody(proto)); err != nil {
		return fmt.Errorf("joinPlay: chunk data: %w", err)
	}
	if err := s.sendPacket(s.ids.PlaySyncPos, syncPositionBody(proto)); err != nil {
		return fmt.Errorf("joinPlay: sync position: %w", err)
	}
	title := fmt.Sprintf("%s is waking up", s.hs.ServerAddress)
	if err := s.sendPacket(s.ids.PlayTitle, titleBody(title)); err != nil {
		return fmt.Errorf("joinPlay: title: %w", err)
	}
	subtitle := "you'll be moved automatically · truetick.gg"
	if err := s.sendPacket(s.ids.PlaySubtitle, titleBody(subtitle)); err != nil {
		return fmt.Errorf("joinPlay: subtitle: %w", err)
	}
	uuid := bossBarUUID(s.t.ID)
	if err := s.sendPacket(s.ids.PlayBossBar, bossBarAdd(uuid, bossBarTitle)); err != nil {
		return fmt.Errorf("joinPlay: boss bar: %w", err)
	}
	return nil
}

// --- big-endian primitive writers -----------------------------------------
//
// protocol.WriteVarInt/WriteString already cover Minecraft's VarInt/String;
// these cover the fixed-width primitives protocol.json calls "native" types
// (i16/i32/i64/f32/f64/bool), written big-endian like every other multi-byte
// field on the wire (matches internal/limbo/nbt's putBE convention).

func putBool(b *bytes.Buffer, v bool) {
	if v {
		b.WriteByte(1)
	} else {
		b.WriteByte(0)
	}
}

func putI16(b *bytes.Buffer, v int16) {
	b.WriteByte(byte(v >> 8))
	b.WriteByte(byte(v))
}

func putI32(b *bytes.Buffer, v int32) {
	for i := 3; i >= 0; i-- {
		b.WriteByte(byte(v >> uint(8*i)))
	}
}

func putU32(b *bytes.Buffer, v uint32) {
	for i := 3; i >= 0; i-- {
		b.WriteByte(byte(v >> uint(8*i)))
	}
}

func putI64(b *bytes.Buffer, v int64) {
	for i := 7; i >= 0; i-- {
		b.WriteByte(byte(v >> uint(8*i)))
	}
}

func putF32(b *bytes.Buffer, v float32) {
	putU32(b, math.Float32bits(v))
}

func putF64(b *bytes.Buffer, v float64) {
	bits := math.Float64bits(v)
	for i := 7; i >= 0; i-- {
		b.WriteByte(byte(bits >> uint(8*i)))
	}
}

// playLoginBody builds the PlayLogin (mcdata "packet_login") body.
//
// Field order/types: limbogen-cache/protocol-1.21.4.json
// play.toClient.types.packet_login (entityId i32, isHardcore bool, worldNames
// array<varint,string>, maxPlayers/viewDistance/simulationDistance varint,
// reducedDebugInfo/enableRespawnScreen/doLimitedCrafting bool, worldState:
// SpawnInfo, enforcesSecureChat bool), then types.SpawnInfo (dimension
// varint, name string, hashedSeed i64, gamemode i8 enum, previousGamemode u8,
// isDebug/isFlat bool, death option<container>, portalCooldown varint,
// [seaLevel varint]).
//
// Version branch: comparing protocol-1.20.5.json / protocol-1.21.1.json
// (protocols 766/767) against protocol-1.21.3.json..protocol-1.21.11.json
// (768..774), SpawnInfo gained a trailing seaLevel VarInt starting at
// protocol 768 (pc/1.21.3) — 766/767 end the container at portalCooldown.
// Every other field is byte-identical across 766..774 (spot-checked 766,
// 767, 768, 769, 770, 774 directly; see task-E4-report.md for the raw dumps).
//
// 775+ (26.x) come from Mojang's own server jars (minecraft-data had 26.1 on
// 2026-09-23 but not 26.2 or 26.3). Read out of ClientboundLoginPacket /
// CommonPlayerSpawnInfo with javap and a decompiler, and confirmed by decoding
// these bytes with each jar's own play codec (cmd/limbogen -codeccheck):
//   - 775 (26.1, jar 97ccd4c0…): identical to 774 (minecraft-data's
//     pc/26.1 packet_login and SpawnInfo agree).
//   - 776 (26.2, jar 823e2250…): an onlineMode bool sits between the spawn info
//     and enforcesSecureChat. false: the limbo never authenticates, which is
//     what a real server sends when it does not (PlayerList passes
//     usesAuthentication()), and it keeps the client from preparing
//     chat-signing keys for a lobby with no chat.
//   - 777 (26.3, jar 33680f5f…): previousGameType is GameType.OPTIONAL_STREAM_CODEC
//     (ByteBufCodecs.OPTIONAL_VAR_INT: none = VarInt 0) instead of a byte where
//     -1 meant none. The game type itself became a VarInt id (idMapper), which
//     for spectator (3) is the same single byte as before.
func (s *session) playLoginBody() []byte {
	proto := s.hs.ProtocolVersion
	var b bytes.Buffer
	putI32(&b, 1)                                    // entity id (fixed decision)
	putBool(&b, false)                               // hardcore
	_ = protocol.WriteVarInt(&b, 1)                  // worldNames: 1 entry
	_ = protocol.WriteString(&b, limboDimensionName) // ... "minecraft:the_end"
	_ = protocol.WriteVarInt(&b, 1)                  // max players (fixed decision)
	_ = protocol.WriteVarInt(&b, limboViewDistance)
	_ = protocol.WriteVarInt(&b, limboSimDistance)
	putBool(&b, false) // reduced debug info
	putBool(&b, true)  // enable respawn screen (fine per fixed decision)
	putBool(&b, false) // do limited crafting

	// worldState (SpawnInfo)
	_ = protocol.WriteVarInt(&b, gen.DimTypeIndex(proto)) // dimension type registry index
	_ = protocol.WriteString(&b, limboDimensionName)      // dimension name
	putI64(&b, 0)                                         // hashed seed (fixed decision)
	b.WriteByte(3)                                        // gamemode: spectator (mapper i8; fixed decision)
	if proto >= 777 {
		_ = protocol.WriteVarInt(&b, 0) // previous gamemode: none (OPTIONAL_VAR_INT, 26.3+)
	} else {
		b.WriteByte(0xFF) // previous gamemode: none (-1 as u8, vanilla's own convention)
	}
	putBool(&b, false)              // is debug
	putBool(&b, false)              // is flat
	putBool(&b, false)              // death location: absent (option flag)
	_ = protocol.WriteVarInt(&b, 0) // portal cooldown (fixed decision)
	if proto >= 768 {
		_ = protocol.WriteVarInt(&b, 0) // sea level: cosmetic only in a void dimension
	}
	if proto >= 776 {
		putBool(&b, false) // online mode: the limbo never authenticates (26.2+)
	}
	putBool(&b, false) // enforces secure chat

	return b.Bytes()
}

// gameEventBody builds the Game Event body for reason 13. protocol.json
// names this mapper value "level_chunks_load_start" (spot-checked in
// protocol-1.21.11.json's mapper for play.toClient.types.packet_game_state_change;
// older cached jsons carry the same numeric id without the mapper
// annotation) — this is vanilla's own "start waiting for level chunks"
// signal, sent before Chunk Data so the client doesn't consider the join
// stalled. Schema: play.toClient.types.packet_game_state_change = {reason:
// u8, gameMode: f32} (limbogen-cache/protocol-1.21.4.json); the float is
// unused for this reason and is zeroed like vanilla does.
func gameEventBody() []byte {
	var b bytes.Buffer
	b.WriteByte(13)
	putF32(&b, 0)
	return b.Bytes()
}

// chunkCenterBody builds the Set Chunk Center (mcdata
// "update_view_position") body for the fixed (0,0) chunk limbo spawns in.
// Schema: play.toClient.types.packet_update_view_position = {chunkX varint,
// chunkZ varint} (limbogen-cache/protocol-1.21.4.json; identical in every
// cached protocol, 766..774).
func chunkCenterBody() []byte {
	var b bytes.Buffer
	_ = protocol.WriteVarInt(&b, 0) // chunk x
	_ = protocol.WriteVarInt(&b, 0) // chunk z
	return b.Bytes()
}

// emptyChunkBody builds the Chunk Data and Update Light (mcdata "map_chunk")
// body for one all-air chunk at (0,0).
//
// Top-level schema: play.toClient.types.packet_map_chunk
// (limbogen-cache/protocol-1.21.4.json) = {x i32, z i32, heightmaps, chunkData:
// buffer<varint-len>, blockEntities: array<varint,chunkBlockEntity>,
// skyLightMask/blockLightMask/emptySkyLightMask/emptyBlockLightMask:
// array<varint,i64>, skyLight/blockLight: array<varint,array<varint,u8>>}.
// All the trailing block-entity/light fields are empty (VarInt 0) per the
// task's fixed decisions.
//
// Version branch (heightmaps): protocol-1.21.4.json (proto 769, and every
// cached protocol below it) encodes heightmaps as a bare "anonymousNbt"
// compound; protocol-1.21.5.json (proto 770) changed it to
// array<varint,{type: varint, data: array<varint,i64>}> — confirmed by
// diffing the two cached protocol.json files' packet_map_chunk.heightmaps
// entry directly. We send the empty form either way: an empty NBT compound
// for proto<770, a zero-length list for proto>=770.
func emptyChunkBody(proto int) []byte {
	var b bytes.Buffer
	putI32(&b, 0) // chunk x
	putI32(&b, 0) // chunk z
	if proto >= 770 {
		_ = protocol.WriteVarInt(&b, 0) // heightmaps: empty list (1.21.5+ encoding)
	} else {
		b.Write(nbt.MarshalNetwork(nbt.Compound(nil))) // heightmaps: empty compound (pre-1.21.5)
	}
	data := emptyChunkSectionData(proto)
	_ = protocol.WriteVarInt(&b, len(data))
	b.Write(data)
	_ = protocol.WriteVarInt(&b, 0) // block entities
	_ = protocol.WriteVarInt(&b, 0) // sky light mask
	_ = protocol.WriteVarInt(&b, 0) // block light mask
	_ = protocol.WriteVarInt(&b, 0) // empty sky light mask
	_ = protocol.WriteVarInt(&b, 0) // empty block light mask
	_ = protocol.WriteVarInt(&b, 0) // sky light arrays
	_ = protocol.WriteVarInt(&b, 0) // block light arrays
	return b.Bytes()
}

// emptyChunkSectionData builds the raw "chunkData" buffer contents: one
// all-air ChunkSection per limboSectionCount, back to back. protocol.json
// only types this field as an opaque buffer — the internal per-section
// layout comes from PrismarineJS/prismarine-chunk (fetched via `gh api`,
// task-E4-report.md has the raw source):
// src/pc/common/PaletteChunkSection.js ChunkSection.write() writes
// `smartBuffer.writeInt16BE(solidBlockCount)` then the block-states
// container; src/pc/1.18/ChunkColumn.js's dump() writes, per section,
// `sections[i].write(smartBuffer); biomes[i].write(smartBuffer)` — i.e.
// block count, then block-states container, then biomes container, no
// separator, repeated per section.
//
// Version branch (775, 26.1): LevelChunkSection.read in Mojang's 26.1 server
// jar (sha1 97ccd4c0ed3f81bbb7bfacddd1090b0c56f9bc51, unobfuscated — read with
// javap and a decompiler, and confirmed by decoding these bytes with that jar's
// own LevelChunkSection) reads a second short, the fluid count, right after the
// non-empty block count; 26.2 and 26.3 read it too. An empty section has no
// fluids either, so it is 0.
func emptyChunkSectionData(proto int) []byte {
	var b bytes.Buffer
	for i := 0; i < limboSectionCount; i++ {
		putI16(&b, 0) // block count: no non-air blocks
		if proto >= 775 {
			putI16(&b, 0) // fluid count: none (26.1+)
		}
		writeSingleValuePalette(&b, proto) // block states: all air (global palette id 0)
		writeSingleValuePalette(&b, proto) // biomes: single biome, local palette id 0
	}
	return b.Bytes()
}

// writeSingleValuePalette writes one PalettedContainer in the single-valued
// form, used identically for both the block-states and biomes
// sub-containers of an empty chunk section: Bits Per Entry byte = 0, then a
// VarInt palette value of 0 (air / biome index 0 — the value is irrelevant
// off in the void, but 0 is always a valid registry/global-palette index).
//
// Source: PrismarineJS/prismarine-chunk src/pc/common/PaletteContainer.js,
// SingleValueContainer.write():
//
//	smartBuffer.writeUInt8(0)              // bitsPerValue is 0 for single value
//	varInt.write(smartBuffer, this.value)
//	if (!this.noSizePrefix) smartBuffer.writeUInt8(0)
//
// noSizePrefix is set from `mcData.version['>=']('1.21.5')` in
// src/pc/1.18/ChunkColumn.js — i.e. protocol 770 (1.21.5) is where the
// trailing zero-length Data Array byte was dropped (computed dynamically
// client-side instead, to save one byte per container). VarInt(0) and
// writeUInt8(0) both encode as the single byte 0x00, so proto<770's third
// byte is byte-identical to a VarInt-encoded zero-length Data Array either
// way.
func writeSingleValuePalette(b *bytes.Buffer, proto int) {
	b.WriteByte(0)                 // bits per entry = 0 (single value)
	_ = protocol.WriteVarInt(b, 0) // palette value
	if proto < 770 {
		b.WriteByte(0) // data array length (dropped from the wire at 1.21.5+)
	}
}

// syncPositionBody builds the Synchronize Player Position (mcdata
// "position") body, spawning the client mid-block at (0.5, 64, 0.5) with an
// all-absolute flags field (no relative deltas) and teleport id 1 — the
// client's Confirm Teleportation reply is skipped by the session's
// wait-loop reader (awaitPacket), it does not need to be echoed back
// per-field.
//
// Version branch: diffing limbogen-cache/protocol-1.20.5.json /
// protocol-1.21.1.json (protocols 766/767) against protocol-1.21.3.json and
// later (768+), the packet's field order and the flags field both changed:
//
//   - 766/767: {x f64, y f64, z f64, yaw f32, pitch f32, flags:
//     PositionUpdateRelatives (bitflags, u8: x,y,z,yaw,pitch), teleportId
//     varint} — teleport id LAST, no delta fields.
//   - 768+: {teleportId varint, x/y/z f64, dx/dy/dz f64 (new — deltas used
//     only when the matching relative flag bit is set), yaw/pitch f32,
//     flags: PositionUpdateRelatives (bitflags, u32: x,y,z,yaw,pitch,
//     dx,dy,dz,yawDelta)} — teleport id FIRST. Spot-checked 768, 769, 770,
//     771, 772, 773, 774: all identical to each other.
func syncPositionBody(proto int) []byte {
	var b bytes.Buffer
	if proto < 768 {
		putF64(&b, limboSpawnX)
		putF64(&b, limboSpawnY)
		putF64(&b, limboSpawnZ)
		putF32(&b, 0)                   // yaw
		putF32(&b, 0)                   // pitch
		b.WriteByte(0)                  // flags: u8, all-absolute
		_ = protocol.WriteVarInt(&b, 1) // teleport id
		return b.Bytes()
	}
	_ = protocol.WriteVarInt(&b, 1) // teleport id
	putF64(&b, limboSpawnX)
	putF64(&b, limboSpawnY)
	putF64(&b, limboSpawnZ)
	putF64(&b, 0) // dx (unused when flags=0: absolute teleport)
	putF64(&b, 0) // dy
	putF64(&b, 0) // dz
	putF32(&b, 0) // yaw
	putF32(&b, 0) // pitch
	putU32(&b, 0) // flags: u32, all-absolute
	return b.Bytes()
}

// titleBody builds the body shared by Set Title Text and Set Title
// Subtitle: both are `{text: anonymousNbt}` (limbogen-cache/protocol-1.21.4.json
// play.toClient.types.packet_set_title_text / packet_set_title_subtitle,
// identical shape) — a bare NBT text component, not JSON (1.20.3+ changed
// title packets from JSON chat to NBT).
func titleBody(text string) []byte {
	return nbt.Text(text)
}

// bossBarUUID derives a stable-per-server boss bar entity UUID from the
// backend server's id, so repeated Add/Update calls across a session's
// lifetime (E5 updates health as the real server boots) reference the same
// bar without threading a UUID value through every call site. This is not a
// security boundary, just needs to be deterministic and collision-free in
// practice — sha256 truncated to 16 bytes gives both.
func bossBarUUID(serverID string) [16]byte {
	sum := sha256.Sum256([]byte("mchost-limbo-bossbar:" + serverID))
	var id [16]byte
	copy(id[:], sum[:16])
	return id
}

// bossBarAdd builds a Boss Bar body for action 0 (Add): entity uuid, action,
// title, health, color, dividers, flags.
//
// Schema: play.toClient.types.packet_boss_bar
// (limbogen-cache/protocol-1.21.4.json) = {entityUUID: UUID, action: varint,
// title/health/color/dividers/flags: switch on action}. The switch's
// `fields` maps show title/health/color/dividers/flags all present at action
// 0 (Add) — {"0":"anonymousNbt"} for title, {"0":"f32"} for health, etc. —
// confirmed identical in every cached protocol (766..774).
//
// Color enum: protocol.json leaves "color" as a bare varint (no named
// mapper); the numeric ids come from GeyserMC/MCProtocolLib's
// BossBarColor.java enum order (fetched via `gh api`, task-E4-report.md):
// PINK=0, CYAN=1, RED=2, LIME=3, YELLOW=4, PURPLE=5, WHITE=6 — so 5 is
// Purple. Division enum (same source, BossBarDivision.java): NONE=0.
func bossBarAdd(uuid [16]byte, name string) []byte {
	const (
		actionAdd    = 0
		colorPurple  = 5
		divisionNone = 0
	)
	var b bytes.Buffer
	b.Write(uuid[:])
	_ = protocol.WriteVarInt(&b, actionAdd)
	b.Write(nbt.Text(name))
	putF32(&b, 1.0) // health: full
	_ = protocol.WriteVarInt(&b, colorPurple)
	_ = protocol.WriteVarInt(&b, divisionNone)
	b.WriteByte(0) // flags: none
	return b.Bytes()
}

// bossBarUpdate builds a Boss Bar body for the two post-add mutations
// wake-limbo needs: action 2 (Update Health) and action 3 (Update Title).
// GeyserMC/MCProtocolLib's BossBarAction.java enum order confirms both ids
// (ADD=0, REMOVE=1, UPDATE_HEALTH=2, UPDATE_TITLE=3, UPDATE_STYLE=4,
// UPDATE_FLAGS=5) and matches protocol.json's per-action switch fields
// (health present at actions 0&2, title present at actions 0&3). Only the
// parameter matching action is read; callers pass the other as its zero
// value.
func bossBarUpdate(uuid [16]byte, action int, health float32, name string) []byte {
	var b bytes.Buffer
	b.Write(uuid[:])
	_ = protocol.WriteVarInt(&b, action)
	switch action {
	case bossBarActionUpdateHealth:
		putF32(&b, health)
	case bossBarActionUpdateTitle:
		b.Write(nbt.Text(name))
	}
	return b.Bytes()
}
