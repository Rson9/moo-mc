const ITEM_ICON_MAP: Record<string, string> = {
  sugar_cane: "/mc/item/sugar_cane.png",
  melon_slice: "/mc/item/melon_slice.png",
  melon: "/mc/block/melon_side.png",
  white_wool: "/mc/block/white_wool.png",
  wool: "/mc/block/white_wool.png",
  cooked_chicken: "/mc/item/cooked_chicken.png",
  chicken: "/mc/item/cooked_chicken.png",
  feather: "/mc/item/feather.png",
  egg: "/mc/item/egg.png",
  wheat: "/mc/item/wheat.png",
  wheat_seeds: "/mc/item/wheat_seeds.png",
  bread: "/mc/item/bread.png",
  cooked_beef: "/mc/item/cooked_beef.png",
  carrot: "/mc/item/carrot.png",
  potato: "/mc/item/potato.png",
  apple: "/mc/item/apple.png",
  emerald: "/mc/item/emerald.png",
  diamond: "/mc/item/diamond.png",
  diamond_sword: "/mc/item/diamond_sword.png",
  diamond_pickaxe: "/mc/item/diamond_pickaxe.png",
  diamond_axe: "/mc/item/diamond_axe.png",
  diamond_hoe: "/mc/item/diamond_hoe.png",
  iron_sword: "/mc/item/iron_sword.png",
  iron_pickaxe: "/mc/item/iron_pickaxe.png",
  cobblestone: "/mc/block/cobblestone.png",
  oak_planks: "/mc/block/oak_planks.png",
  torch: "/mc/block/torch.png",
  iron_ingot: "/mc/item/iron_ingot.png",
  raw_iron: "/mc/item/raw_iron.png",
  gold_ingot: "/mc/item/gold_ingot.png",
  redstone: "/mc/item/redstone.png",
  shears: "/mc/item/shears.png",
  bone: "/mc/item/bone.png",
  rotten_flesh: "/mc/item/rotten_flesh.png",
  gunpowder: "/mc/item/gunpowder.png",
  string: "/mc/item/string.png",
  ender_pearl: "/mc/item/ender_pearl.png",
  ender_eye: "/mc/item/ender_eye.png",
};

const ENTITY_ICON_MAP: Record<string, string> = {
  creeper: "/mc/item/gunpowder.png",
  skeleton: "/mc/item/bone.png",
  stray: "/mc/item/bone.png",
  zombie: "/mc/item/rotten_flesh.png",
  husk: "/mc/item/rotten_flesh.png",
  drowned: "/mc/item/rotten_flesh.png",
  spider: "/mc/item/string.png",
  cave_spider: "/mc/item/string.png",
  enderman: "/mc/item/ender_pearl.png",
  iron_golem: "/mc/item/iron_ingot.png",
  villager: "/mc/item/emerald.png",
  sheep: "/mc/block/white_wool.png",
  chicken: "/mc/item/egg.png",
  cow: "/mc/item/cooked_beef.png",
};

const FARM_ICON_MAP: Record<string, string> = {
  sugarcane: "/mc/item/sugar_cane.png",
  melon: "/mc/item/melon_slice.png",
  wool: "/mc/block/white_wool.png",
  chicken: "/mc/item/cooked_chicken.png",
};

export function getItemIcon(name: string): string {
  const key = name.replace(/^minecraft:/, "");
  if (ITEM_ICON_MAP[key]) return ITEM_ICON_MAP[key];
  if (key.includes("wool")) return "/mc/block/white_wool.png";
  if (key.includes("sword")) return "/mc/item/iron_sword.png";
  if (key.includes("pickaxe")) return "/mc/item/iron_pickaxe.png";
  return "/mc/block/barrel_top.png";
}

export function getEntityIcon(name: string, type: string): string {
  if (type === "player") return "/mc/block/carved_pumpkin.png";
  return ENTITY_ICON_MAP[name] || (type === "hostile" ? "/mc/item/iron_sword.png" : "/mc/item/emerald.png");
}

export function getFarmIcon(id: string): string {
  return FARM_ICON_MAP[id] || "/mc/block/barrel_top.png";
}
