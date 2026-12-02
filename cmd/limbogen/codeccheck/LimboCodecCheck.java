// LimboCodecCheck decodes every clientbound packet the wake-limbo engine sent
// with the protocol codecs of the Minecraft server jar it runs against —
// Mojang's own code, the same classes the client decodes with. It is the check
// that a packet LAYOUT is right: internal/limbo's tests pin framing, ids and
// our own reading of each layout, but only Mojang's codec can say the client
// will accept the bytes.
//
// A packet passes only if the codec for its state decodes it to the packet type
// the engine meant to send AND consumes every byte (the client's PacketDecoder
// rejects leftovers the same way). On top of that it checks what the codecs
// leave opaque or registry-relative:
//   - the play Login packet's dimension-type index resolves to minecraft:the_end
//     in the dimension_type registry exactly as the replayed config sent it;
//   - the chunk's section buffer reads back as 16 all-air LevelChunkSections
//     with nothing left over (the client parses that buffer after decoding);
//   - the_end still has height 256 and min_y 0 (the engine sends 16 sections).
//
// It needs Mojang's unobfuscated class names, so it runs against 26.1+ jars
// (protocol 775+). cmd/limbogen embeds this file and runs it; see -codeccheck:
//
//	LIMBO_WIRE_DUMP=<dir> go test ./internal/limbo -run TestWalkEverySupportedProtocol -count=1
//	go run ./cmd/limbogen -codeccheck <dir> -protocols 775,776,777
//
// The dump format is internal/limbo/walk_test.go's writeWireDump.
import com.mojang.serialization.Lifecycle;
import io.netty.buffer.ByteBuf;
import io.netty.buffer.Unpooled;
import java.io.DataInputStream;
import java.io.FileInputStream;
import java.lang.reflect.Field;
import java.nio.charset.StandardCharsets;
import java.util.ArrayList;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Map;
import java.util.Optional;
import net.minecraft.SharedConstants;
import net.minecraft.core.MappedRegistry;
import net.minecraft.core.RegistrationInfo;
import net.minecraft.core.Registry;
import net.minecraft.core.RegistryAccess;
import net.minecraft.core.registries.BuiltInRegistries;
import net.minecraft.core.registries.Registries;
import net.minecraft.network.FriendlyByteBuf;
import net.minecraft.network.ProtocolInfo;
import net.minecraft.network.RegistryFriendlyByteBuf;
import net.minecraft.network.protocol.Packet;
import net.minecraft.network.protocol.configuration.ClientboundRegistryDataPacket;
import net.minecraft.network.protocol.configuration.ConfigurationProtocols;
import net.minecraft.network.protocol.game.ClientboundLevelChunkPacketData;
import net.minecraft.network.protocol.game.ClientboundLoginPacket;
import net.minecraft.network.protocol.game.CommonPlayerSpawnInfo;
import net.minecraft.network.protocol.game.GameProtocols;
import net.minecraft.network.protocol.login.LoginProtocols;
import net.minecraft.resources.Identifier;
import net.minecraft.resources.ResourceKey;
import net.minecraft.server.Bootstrap;
import net.minecraft.world.level.GameType;
import net.minecraft.world.level.biome.Biome;
import net.minecraft.world.level.chunk.LevelChunkSection;
import net.minecraft.world.level.chunk.PalettedContainerFactory;
import net.minecraft.world.level.dimension.DimensionType;

public class LimboCodecCheck {
    // The engine's PacketIDs field name -> the packet type Mojang's codec must
    // decode it as. "captured" frames are the replayed config phase: they are
    // decoded too, whatever type they turn out to be.
    static final Map<String, String> EXPECTED = Map.ofEntries(
            Map.entry("LoginSuccess", "minecraft:login_finished"),
            Map.entry("LoginPluginRequest", "minecraft:custom_query"),
            Map.entry("CfgSelectKnownPacks", "minecraft:select_known_packs"),
            Map.entry("CfgRegistryData", "minecraft:registry_data"),
            Map.entry("CfgFinish", "minecraft:finish_configuration"),
            Map.entry("PlayLogin", "minecraft:login"),
            Map.entry("PlayGameEvent", "minecraft:game_event"),
            Map.entry("PlayChunkCenter", "minecraft:set_chunk_cache_center"),
            Map.entry("PlayChunkData", "minecraft:level_chunk_with_light"),
            Map.entry("PlaySyncPos", "minecraft:player_position"),
            Map.entry("PlayTitle", "minecraft:set_title_text"),
            Map.entry("PlaySubtitle", "minecraft:set_subtitle_text"),
            Map.entry("PlayActionBar", "minecraft:set_action_bar_text"),
            Map.entry("PlayBossBar", "minecraft:boss_event"),
            Map.entry("PlayKeepAlive", "minecraft:keep_alive"),
            Map.entry("PlaySound", "minecraft:sound"),
            Map.entry("PlayDisconnect", "minecraft:disconnect"),
            Map.entry("PlayTransfer", "minecraft:transfer"));

    static final int LIMBO_SECTIONS = 16; // internal/limbo/play.go limboSectionCount

    static int problems = 0;

    public static void main(String[] args) throws Exception {
        SharedConstants.tryDetectVersion();
        Bootstrap.bootStrap();
        int jarProto = SharedConstants.getProtocolVersion();
        System.out.println("server jar protocol " + jarProto);
        for (String path : args) {
            check(path, jarProto);
        }
        if (problems > 0) {
            System.out.println("FAIL: " + problems + " problem(s)");
            System.exit(1);
        }
        System.out.println("PASS");
    }

    record Frame(int state, String label, byte[] bytes) {}

    static void problem(String msg) {
        problems++;
        System.out.println("  PROBLEM: " + msg);
    }

    static void check(String path, int jarProto) throws Exception {
        List<Frame> frames = new ArrayList<>();
        int proto;
        try (DataInputStream in = new DataInputStream(new FileInputStream(path))) {
            String magic = new String(in.readNBytes(10), StandardCharsets.US_ASCII);
            if (!magic.equals("LIMBOWIRE1")) {
                throw new IllegalArgumentException(path + ": not a limbo wire dump");
            }
            proto = in.readInt();
            while (in.available() > 0) {
                int state = in.readUnsignedByte();
                String label = new String(in.readNBytes(in.readUnsignedShort()), StandardCharsets.UTF_8);
                byte[] bytes = in.readNBytes(in.readInt());
                frames.add(new Frame(state, label, bytes));
            }
        }
        System.out.println(path + ": protocol " + proto + ", " + frames.size() + " frames");
        if (proto != jarProto) {
            problem("dump is protocol " + proto + " but this server jar speaks " + jarProto);
            return;
        }

        ProtocolInfo<?> login = LoginProtocols.CLIENTBOUND;
        ProtocolInfo<?> config = ConfigurationProtocols.CLIENTBOUND;
        ProtocolInfo<?> play = null;
        Map<ResourceKey<?>, List<Identifier>> synced = new LinkedHashMap<>();
        Map<Identifier, String> dimensionTypeData = new LinkedHashMap<>();
        RegistryAccess access = null;

        for (Frame f : frames) {
            ProtocolInfo<?> info;
            switch (f.state()) {
                case 0 -> info = login;
                case 1 -> info = config;
                case 2 -> {
                    if (play == null) {
                        access = buildAccess(synced);
                        play = GameProtocols.CLIENTBOUND_TEMPLATE.bind(RegistryFriendlyByteBuf.decorator(access));
                    }
                    info = play;
                }
                default -> throw new IllegalStateException("bad state " + f.state());
            }
            ByteBuf buf = Unpooled.wrappedBuffer(f.bytes());
            Packet<?> packet;
            try {
                packet = info.codec().decode(buf);
            } catch (Exception e) {
                problem(f.label() + ": Mojang's " + info.id() + " codec refused it: " + e);
                continue;
            }
            String type = packet.type().id().toString();
            String want = EXPECTED.get(f.label());
            if (want != null && !want.equals(type)) {
                problem(f.label() + ": decoded as " + type + ", want " + want);
            }
            if (buf.readableBytes() != 0) {
                problem(f.label() + " (" + type + "): " + buf.readableBytes() + " byte(s) left over after decoding");
            }
            System.out.println("  ok " + f.label() + " -> " + type + " (" + f.bytes().length + " B)");

            if (packet instanceof ClientboundRegistryDataPacket reg) {
                List<Identifier> ids = new ArrayList<>();
                reg.entries().forEach(e -> ids.add(e.id()));
                synced.put(reg.registry(), ids);
                if (reg.registry().equals(Registries.DIMENSION_TYPE)) {
                    reg.entries().forEach(e -> dimensionTypeData.put(e.id(), e.data().map(Object::toString).orElse("")));
                }
            }
            if (packet instanceof ClientboundLoginPacket lp) {
                checkLogin(lp, dimensionTypeData);
            }
            if (f.label().equals("PlayChunkData")) {
                checkSections(packet, access);
            }
        }
    }

    static void checkLogin(ClientboundLoginPacket lp, Map<Identifier, String> dimensionTypeData) throws Exception {
        CommonPlayerSpawnInfo s = lp.commonPlayerSpawnInfo();
        String dimType = s.dimensionType().unwrapKey().map(k -> k.identifier().toString()).orElse("<direct>");
        if (!dimType.equals("minecraft:the_end")) {
            problem("PlayLogin: dimension type index resolves to " + dimType + ", want minecraft:the_end");
        }
        if (!s.dimension().identifier().toString().equals("minecraft:the_end")) {
            problem("PlayLogin: dimension " + s.dimension().identifier() + ", want minecraft:the_end");
        }
        if (s.gameType() != GameType.SPECTATOR) {
            problem("PlayLogin: game type " + s.gameType() + ", want SPECTATOR");
        }
        // null in 26.1/26.2, Optional in 26.3+: "none" either way.
        Object prev = s.getClass().getMethod("previousGameType").invoke(s);
        if (prev != null && !Optional.empty().equals(prev)) {
            problem("PlayLogin: previous game type " + prev + ", want none");
        }
        String end = dimensionTypeData.get(Identifier.withDefaultNamespace("the_end"));
        if (end == null) {
            problem("config never sent minecraft:the_end in dimension_type");
        } else if (!end.matches(".*\\bheight:256\\b.*") || !end.matches(".*\\bmin_y:0\\b.*")) {
            problem("the_end is no longer height 256 / min_y 0 — the engine's 16 sections are wrong: " + end);
        } else {
            System.out.println("     the_end as synced: height:256, min_y:0 (" + end.length() + " chars of NBT)");
        }
        System.out.println("     login: dimension type " + dimType + ", game type " + s.gameType() + ", previous " + prev);
    }

    static void checkSections(Packet<?> packet, RegistryAccess access) throws Exception {
        Object data;
        try {
            data = packet.getClass().getMethod("chunkData").invoke(packet); // 26.3+: record
        } catch (NoSuchMethodException e) {
            data = packet.getClass().getMethod("getChunkData").invoke(packet); // 26.1, 26.2
        }
        FriendlyByteBuf buf = ((ClientboundLevelChunkPacketData) data).getReadBuffer();
        PalettedContainerFactory factory = PalettedContainerFactory.create(access);
        for (int i = 0; i < LIMBO_SECTIONS; i++) {
            LevelChunkSection section = new LevelChunkSection(factory);
            try {
                section.read(buf);
            } catch (Exception e) {
                problem("chunk section " + i + " does not parse: " + e);
                return;
            }
            if (!section.hasOnlyAir()) {
                problem("chunk section " + i + " is not all air");
            }
        }
        if (buf.readableBytes() != 0) {
            problem("chunk section buffer: " + buf.readableBytes() + " byte(s) left after " + LIMBO_SECTIONS + " sections");
        }
        System.out.println("     chunk: " + LIMBO_SECTIONS + " all-air sections, buffer fully consumed");
    }

    // buildAccess registers the synced dimension types and biomes under their
    // real keys, in the order the config phase sent them (network ids are that
    // order), with placeholder values: decoding a holder id or a biome palette
    // entry only needs the key at that id, never the value.
    static RegistryAccess buildAccess(Map<ResourceKey<?>, List<Identifier>> synced) throws Exception {
        List<Registry<?>> regs = new ArrayList<>();
        BuiltInRegistries.REGISTRY.forEach(regs::add);
        regs.add(placeholders(Registries.DIMENSION_TYPE, DimensionType.class, synced.get(Registries.DIMENSION_TYPE)));
        regs.add(placeholders(Registries.BIOME, Biome.class, synced.get(Registries.BIOME)));
        return new RegistryAccess.ImmutableRegistryAccess(regs).freeze();
    }

    static <T> Registry<T> placeholders(ResourceKey<? extends Registry<T>> key, Class<T> cls, List<Identifier> ids) throws Exception {
        if (ids == null) {
            throw new IllegalStateException("config never synced " + key);
        }
        Field f = sun.misc.Unsafe.class.getDeclaredField("theUnsafe");
        f.setAccessible(true);
        sun.misc.Unsafe unsafe = (sun.misc.Unsafe) f.get(null);
        MappedRegistry<T> reg = new MappedRegistry<>(key, Lifecycle.stable());
        for (Identifier id : ids) {
            reg.register(ResourceKey.create(key, id), cls.cast(unsafe.allocateInstance(cls)), RegistrationInfo.BUILT_IN);
        }
        return reg.freeze();
    }
}
