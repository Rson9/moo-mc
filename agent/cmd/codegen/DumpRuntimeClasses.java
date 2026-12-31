import com.google.gson.Gson;
import com.google.gson.GsonBuilder;
import net.minecraft.SharedConstants;
import net.minecraft.core.registries.BuiltInRegistries;
import net.minecraft.server.Bootstrap;
import net.minecraft.world.effect.MobEffect;
import net.minecraft.world.level.block.*;
import net.minecraft.world.level.block.state.BlockBehaviour;
import net.minecraft.world.level.block.state.properties.IntegerProperty;
import net.minecraft.world.level.block.state.properties.Property;

import java.lang.reflect.Method;
import java.nio.file.Files;
import java.nio.file.Path;
import java.util.*;

/**
 * Extracts official MC runtime Java class-hierarchy facts that are not encoded in JSON reports:
 *   - Block Java class traits (Fallable/FallingBlock, CarpetBlock/MossyCarpetBlock, AbstractFurnaceBlock,
 *     storage containers, workstations, EntityBlock, useWithoutItem interactables, damaging & crop classes)
 *   - MobEffectCategory (HARMFUL / BENEFICIAL / NEUTRAL) for all registered MobEffects
 *
 * Run against the unpacked official MC server JAR + libraries before cmd/codegen:
 *   javac -cp "data/server_unpacked/versions/26.4.1/server-26.4.1.jar:data/server_unpacked/libraries/..." cmd/codegen/DumpRuntimeClasses.java
 *   java  -cp "cmd/codegen:..." DumpRuntimeClasses data/reports/reports/runtime_classes.json
 */
public class DumpRuntimeClasses {
    public static void main(String[] args) throws Exception {
        Path outPath = Path.of(args.length > 0 ? args[0] : "data/reports/reports/runtime_classes.json");
        Files.createDirectories(outPath.getParent());

        SharedConstants.tryDetectVersion();
        Bootstrap.bootStrap();

        Method baseUseWithoutItem = null;
        for (Method m : BlockBehaviour.class.getDeclaredMethods()) {
            if (m.getName().equals("useWithoutItem")) {
                baseUseWithoutItem = m;
                break;
            }
        }
        if (baseUseWithoutItem == null) {
            throw new IllegalStateException("BlockBehaviour.useWithoutItem not found");
        }

        Map<String, Object> root = new LinkedHashMap<>();
        Map<String, Map<String, Object>> blocks = new TreeMap<>();

        for (var entry : BuiltInRegistries.BLOCK.entrySet()) {
            String name = entry.getKey().identifier().getPath();
            Block b = entry.getValue();

            boolean isFalling = (b instanceof Fallable) || (b instanceof FallingBlock) || (b instanceof PointedDripstoneBlock);
            boolean isCarpet = (b instanceof CarpetBlock) || (b instanceof MossyCarpetBlock);
            boolean isFurnace = (b instanceof AbstractFurnaceBlock);
            boolean isStorageContainer = (b instanceof AbstractChestBlock<?>)
                    || (b instanceof BarrelBlock)
                    || (b instanceof ShulkerBoxBlock)
                    || (b instanceof HopperBlock)
                    || (b instanceof DispenserBlock)
                    || (b instanceof CrafterBlock);
            boolean isWorkstation = (b instanceof CraftingTableBlock)
                    || (b instanceof AbstractFurnaceBlock)
                    || (b instanceof AnvilBlock)
                    || (b instanceof EnchantingTableBlock)
                    || (b instanceof BrewingStandBlock)
                    || (b instanceof GrindstoneBlock)
                    || (b instanceof StonecutterBlock)
                    || (b instanceof LoomBlock)
                    || (b instanceof CartographyTableBlock)
                    || (b instanceof ComposterBlock)
                    || (b instanceof LecternBlock)
                    || (b instanceof AbstractCauldronBlock)
                    || (b == Blocks.FLETCHING_TABLE);
            boolean hasBlockEntity = (b instanceof EntityBlock);
            boolean isDamaging = (b instanceof BaseFireBlock)
                    || (b instanceof CampfireBlock)
                    || (b instanceof MagmaBlock)
                    || (b instanceof CactusBlock)
                    || (b instanceof SweetBerryBushBlock)
                    || (b instanceof WitherRoseBlock)
                    || (b instanceof LavaCauldronBlock)
                    || (b == Blocks.LAVA)
                    || (b instanceof PointedDripstoneBlock);
            boolean isMovementTrap = (b instanceof PowderSnowBlock)
                    || (b instanceof WebBlock)
                    || (b instanceof SculkShriekerBlock)
                    || (b instanceof BrittleIceBlock);
            boolean isCrop = (b instanceof CropBlock)
                    || (b instanceof NetherWartBlock)
                    || (b instanceof CocoaBlock)
                    || (b instanceof SweetBerryBushBlock)
                    || (b instanceof PitcherCropBlock);

            int cropMaxAge = -1;
            if (isCrop) {
                for (Property<?> prop : b.getStateDefinition().getProperties()) {
                    if (prop.getName().equals("age") && prop instanceof IntegerProperty ip) {
                        int mx = -1;
                        for (int v : ip.getPossibleValues()) {
                            if (v > mx) mx = v;
                        }
                        cropMaxAge = mx;
                        break;
                    }
                }
            }

            boolean isInteractable = false;
            Class<?> cls = b.getClass();
            while (cls != null && cls != BlockBehaviour.class && cls != Object.class) {
                try {
                    cls.getDeclaredMethod(baseUseWithoutItem.getName(), baseUseWithoutItem.getParameterTypes());
                    isInteractable = true;
                    break;
                } catch (NoSuchMethodException ignored) {
                    cls = cls.getSuperclass();
                }
            }

            Map<String, Object> m = new LinkedHashMap<>();
            if (isFalling) m.put("isFalling", true);
            if (isCarpet) m.put("isCarpet", true);
            if (isFurnace) m.put("isFurnace", true);
            if (isStorageContainer) m.put("isStorageContainer", true);
            if (isWorkstation) m.put("isWorkstation", true);
            if (isInteractable) m.put("isInteractable", true);
            if (hasBlockEntity) m.put("hasBlockEntity", true);
            if (isDamaging) m.put("isDamaging", true);
            if (isMovementTrap) m.put("isMovementTrap", true);
            if (isCrop) {
                m.put("isCrop", true);
                m.put("cropMaxAge", cropMaxAge);
            }
            if (!m.isEmpty()) {
                blocks.put(name, m);
            }
        }

        Map<String, String> mobEffects = new TreeMap<>();
        for (var entry : BuiltInRegistries.MOB_EFFECT.entrySet()) {
            String name = entry.getKey().identifier().getPath();
            MobEffect me = entry.getValue();
            mobEffects.put(name, me.getCategory().name());
        }

        root.put("blocks", blocks);
        root.put("mobEffects", mobEffects);

        Gson gson = new GsonBuilder().setPrettyPrinting().disableHtmlEscaping().create();
        Files.writeString(outPath, gson.toJson(root));
        System.out.printf("Wrote %s: %d classified blocks, %d mobEffects%n",
                outPath, blocks.size(), mobEffects.size());
    }
}
