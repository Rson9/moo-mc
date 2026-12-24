const fs = require("fs");
const { MARK_LIMIT } = require("./prompt");

class MarkStore {
  constructor(filePath = "/tmp/moo-agent-marks.json") {
    this.filePath = filePath;
    this.items = [];
    try {
      if (fs.existsSync(filePath)) {
        const raw = JSON.parse(fs.readFileSync(filePath, "utf8"));
        if (Array.isArray(raw)) this.items = raw.slice(0, MARK_LIMIT);
      }
    } catch {}
  }

  persist() {
    try {
      fs.writeFileSync(this.filePath, JSON.stringify(this.items, null, 2));
    } catch {}
  }

  list() {
    return this.items.map((m) => ({ ...m }));
  }

  save(name, pos, note = "") {
    const idx = this.items.findIndex((m) => m.name === name);
    const entry = { name, pos, ...(note ? { note } : {}) };
    if (idx !== -1) {
      this.items[idx] = entry;
    } else {
      if (this.items.length >= MARK_LIMIT) {
        return { ok: false, reason: "limit_reached", hint: `最多只能记住 ${MARK_LIMIT} 个地点，请先 delete 删掉一个再保存。` };
      }
      this.items.push(entry);
    }
    this.persist();
    return { ok: true, saved: entry, count: this.items.length };
  }

  remove(name) {
    const before = this.items.length;
    this.items = this.items.filter((m) => m.name !== name);
    if (this.items.length === before) {
      return { ok: false, reason: "not_found", hint: "没有找到这个名称的地点书签" };
    }
    this.persist();
    return { ok: true, deleted: name, count: this.items.length };
  }
}

module.exports = { MarkStore };
