const { Vec3 } = require("vec3");

const FARM_CHESTS = [
  { id: "sugarcane", name: "自动甘蔗机", pos: new Vec3(285, 65, -480), layer: "地面西北" },
  { id: "melon",     name: "自动瓜田",   pos: new Vec3(324, 65, -489), layer: "地面东北" },
  { id: "wool",      name: "自动剪羊毛", pos: new Vec3(328, 65, -453), layer: "地面东南" },
  { id: "chicken",   name: "自动烤鸡机", pos: new Vec3(322, 27, -456), layer: "红石工业层", rconOnly: true },
];

const HOSTILE_NAMES = new Set([
  "zombie", "skeleton", "creeper", "spider", "cave_spider", "enderman",
  "witch", "drowned", "husk", "stray", "pillager", "phantom", "slime",
]);

module.exports = { FARM_CHESTS, HOSTILE_NAMES };
