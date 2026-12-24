const { Vec3 } = require("vec3");

const LANDMARKS = {
  plaza:      { x: 304, y: 66, z: -468, label: "中央广场" },
  north_gate: { x: 304, y: 66, z: -492, label: "北门" },
  south_gate: { x: 304, y: 66, z: -436, label: "南门" },
  west_gate:  { x: 276, y: 66, z: -464, label: "西门" },
  east_gate:  { x: 332, y: 66, z: -464, label: "东门" },
  farm:       { x: 294, y: 66, z: -473, label: "西北农田" },
  pasture:    { x: 328, y: 66, z: -452, label: "东南牧场" },
  storage:    { x: 281, y: 66, z: -441, label: "西南大仓库" },
  home:       { x: 315, y: 66, z: -469, label: "Minorcell家" },
};

const FARM_CHESTS = [
  { id: "sugarcane", name: "自动甘蔗机", pos: new Vec3(285, 65, -480), layer: "地面西北" },
  { id: "melon",     name: "自动瓜田",   pos: new Vec3(324, 65, -489), layer: "地面东北" },
  { id: "wool",      name: "自动剪羊毛", pos: new Vec3(328, 65, -453), layer: "地面东南" },
  { id: "chicken",   name: "自动烤鸡机", pos: new Vec3(322, 27, -456), layer: "红石工业层", rconOnly: true },
];

const STORAGE_CHEST = new Vec3(277, 66, -440);

const HOSTILE_NAMES = new Set([
  "zombie", "skeleton", "creeper", "spider", "cave_spider", "enderman",
  "witch", "drowned", "husk", "stray", "pillager", "phantom", "slime",
]);

module.exports = { LANDMARKS, FARM_CHESTS, STORAGE_CHEST, HOSTILE_NAMES };
