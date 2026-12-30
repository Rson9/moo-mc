import com.google.gson.Gson;
import com.google.gson.GsonBuilder;
import net.minecraft.SharedConstants;
import net.minecraft.core.BlockPos;
import net.minecraft.core.Direction;
import net.minecraft.core.component.DataComponentInitializers;
import net.minecraft.core.component.DataComponentMap;
import net.minecraft.core.component.DataComponents;
import net.minecraft.core.registries.BuiltInRegistries;
import net.minecraft.data.registries.VanillaRegistries;
import net.minecraft.resources.ResourceKey;
import net.minecraft.server.Bootstrap;
import net.minecraft.world.entity.EntityDimensions;
import net.minecraft.world.entity.EntityType;
import net.minecraft.world.food.FoodProperties;
import net.minecraft.world.item.Item;
import net.minecraft.world.item.component.ItemAttributeModifiers;
import net.minecraft.world.item.equipment.Equippable;
import net.minecraft.world.level.EmptyBlockGetter;
import net.minecraft.world.level.block.Block;
import net.minecraft.world.level.block.state.BlockBehaviour;
import net.minecraft.world.level.block.state.BlockState;
import net.minecraft.world.phys.shapes.VoxelShape;

import java.lang.reflect.Field;
import java.nio.file.Files;
import java.nio.file.Path;
import java.util.*;

public class DumpProps {
    public static void main(String[] args) throws Exception {
        Path outDir = Path.of(args.length > 0 ? args[0] : "data/reports");
        Files.createDirectories(outDir);

        SharedConstants.tryDetectVersion();
        Bootstrap.bootStrap();
        BuiltInRegistries.DATA_COMPONENT_INITIALIZERS
                .build(VanillaRegistries.createWorldLookup())
                .forEach(DataComponentInitializers.PendingComponents::apply);

        Gson gson = new GsonBuilder().disableHtmlEscaping().create();

        Field hasCollField = BlockBehaviour.class.getDeclaredField("hasCollision");
        hasCollField.setAccessible(true);

        // 1. Blocks (all 1,311 blocks) + per-state lightEmission (all 37,840 states)
        Map<String, Map<String, Object>> blocksOut = new TreeMap<>();
        Map<Integer, Integer> stateLightOut = new TreeMap<>();
        for (Map.Entry<ResourceKey<Block>, Block> entry : BuiltInRegistries.BLOCK.entrySet()) {
            String name = entry.getKey().identifier().getPath();
            Block block = entry.getValue();
            for (BlockState ps : block.getStateDefinition().getPossibleStates()) {
                int le = ps.getLightEmission();
                if (le > 0) {
                    stateLightOut.put(Block.getId(ps), le);
                }
            }
            BlockState st = block.defaultBlockState();

            boolean hasCollision = hasCollField.getBoolean(block);
            boolean emptyShape = !hasCollision;
            boolean fullCube = false;
            double minY = 0.0;
            double maxY = hasCollision ? 1.0 : 0.0;
            if (hasCollision) {
                try {
                    VoxelShape shape = st.getCollisionShape(EmptyBlockGetter.INSTANCE, BlockPos.ZERO);
                    emptyShape = shape.isEmpty();
                    if (!emptyShape) {
                        minY = shape.min(Direction.Axis.Y);
                        maxY = shape.max(Direction.Axis.Y);
                        fullCube = Block.isShapeFullBlock(shape);
                    } else {
                        maxY = 0.0;
                    }
                } catch (Throwable ignored) {
                    // Dynamic block entities (e.g. moving_piston) fall back to hasCollision
                }
            }

            Map<String, Object> m = new LinkedHashMap<>();
            m.put("hasCollision", hasCollision);
            m.put("emptyShape", emptyShape);
            m.put("fullCube", fullCube);
            m.put("minY", Math.round(minY * 10000.0) / 10000.0);
            m.put("maxY", Math.round(maxY * 10000.0) / 10000.0);
            m.put("friction", Math.round(block.getFriction() * 10000.0) / 10000.0);
            m.put("speedFactor", Math.round(block.getSpeedFactor() * 10000.0) / 10000.0);
            m.put("jumpFactor", Math.round(block.getJumpFactor() * 10000.0) / 10000.0);
            m.put("destroyTime", Math.round(block.defaultDestroyTime() * 10000.0) / 10000.0);
            m.put("blastResistance", Math.round(block.getExplosionResistance() * 10000.0) / 10000.0);
            m.put("canOcclude", st.canOcclude());
            m.put("requiresTool", st.requiresCorrectToolForDrops());
            m.put("replaceable", st.canBeReplaced());
            m.put("lightEmission", st.getLightEmission());
            m.put("hasFluid", !st.getFluidState().isEmpty());
            m.put("isAir", st.isAir());
            blocksOut.put(name, m);
        }
        Files.writeString(outDir.resolve("blocks_props.json"), gson.toJson(blocksOut));
        Files.writeString(outDir.resolve("state_light.json"), gson.toJson(stateLightOut));

        // 2. Items (all 1,686 items)
        Map<String, Map<String, Object>> itemsOut = new TreeMap<>();
        for (Map.Entry<ResourceKey<Item>, Item> entry : BuiltInRegistries.ITEM.entrySet()) {
            String name = entry.getKey().identifier().getPath();
            Item item = entry.getValue();
            DataComponentMap comps = item.components();

            Map<String, Object> m = new LinkedHashMap<>();
            Integer maxStack = comps.get(DataComponents.MAX_STACK_SIZE);
            m.put("maxStack", maxStack != null ? maxStack : 64);

            Integer maxDmg = comps.get(DataComponents.MAX_DAMAGE);
            if (maxDmg != null && maxDmg > 0) {
                m.put("maxDamage", maxDmg);
            }

            FoodProperties food = comps.get(DataComponents.FOOD);
            if (food != null) {
                m.put("foodNutrition", food.nutrition());
                m.put("foodSaturation", Math.round(food.saturation() * 1000.0) / 1000.0);
                if (food.canAlwaysEat()) {
                    m.put("canAlwaysEat", true);
                }
            }

            Equippable eq = comps.get(DataComponents.EQUIPPABLE);
            if (eq != null) {
                m.put("equipSlot", eq.slot().getSerializedName());
            }

            if (comps.has(DataComponents.COOKING_FUEL)) {
                m.put("isFuel", true);
            }

            ItemAttributeModifiers am = comps.get(DataComponents.ATTRIBUTE_MODIFIERS);
            if (am != null && !am.modifiers().isEmpty()) {
                for (ItemAttributeModifiers.Entry e : am.modifiers()) {
                    String attr = e.attribute().getRegisteredName();
                    double amt = e.modifier().amount();
                    if ("minecraft:armor".equals(attr)) {
                        m.put("armor", Math.round(amt * 100.0) / 100.0);
                    } else if ("minecraft:armor_toughness".equals(attr)) {
                        m.put("armorToughness", Math.round(amt * 100.0) / 100.0);
                    } else if ("minecraft:attack_damage".equals(attr)) {
                        m.put("attackDamage", Math.round(amt * 100.0) / 100.0);
                    } else if ("minecraft:attack_speed".equals(attr)) {
                        m.put("attackSpeed", Math.round(amt * 1000.0) / 1000.0);
                    } else if ("minecraft:knockback_resistance".equals(attr)) {
                        m.put("knockbackResistance", Math.round(amt * 1000.0) / 1000.0);
                    }
                }
            }
            itemsOut.put(name, m);
        }
        Files.writeString(outDir.resolve("items_props.json"), gson.toJson(itemsOut));

        // 3. Entities (all 163 entity types)
        Map<String, Map<String, Object>> entitiesOut = new TreeMap<>();
        for (Map.Entry<ResourceKey<EntityType<?>>, EntityType<?>> entry : BuiltInRegistries.ENTITY_TYPE.entrySet()) {
            String name = entry.getKey().identifier().getPath();
            EntityType<?> et = entry.getValue();
            EntityDimensions dim = et.getDimensions();

            Map<String, Object> m = new LinkedHashMap<>();
            m.put("category", et.getCategory().getSerializedName());
            m.put("friendly", et.getCategory().isFriendly());
            m.put("width", Math.round(dim.width() * 1000.0) / 1000.0);
            m.put("height", Math.round(dim.height() * 1000.0) / 1000.0);
            m.put("eyeHeight", Math.round(dim.eyeHeight() * 1000.0) / 1000.0);
            if (et.fireImmune()) {
                m.put("fireImmune", true);
            }
            entitiesOut.put(name, m);
        }
        Files.writeString(outDir.resolve("entities_props.json"), gson.toJson(entitiesOut));

        Bootstrap.STDOUT.printf("Dumped %d blocks, %d items, %d entities to %s%n",
                blocksOut.size(), itemsOut.size(), entitiesOut.size(), outDir);
    }
}
