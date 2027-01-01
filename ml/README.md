# Local Cerebellum Training & Data Pipeline

## Runtime policy safety gate

`policy_weights.bin` is loaded by `agent/internal/tools/nn_policy.go` ONLY when a companion
`policy_meta.json` exists with `"enabled": true` and matching schema. Without validated metadata the
weights file is ignored completely (no shadow inference; no GoalNet or InvNet influence) and the
IAUS/GOAP rule planner remains active. Legacy weights are not kept on the server; retraining produces
both `policy_weights.bin` and `policy_meta.json` together.

## Data accumulation

Every autonomous cerebellum cycle writes one `rl_traces` row (`source=auto`) containing:

- 36-dim pre-action obs (`obs_blob`) and post-action `next_obs_blob`
- action, reward (outcome-adjusted + repeat/no-progress penalty), raw reward/components in `meta_json`
- outcome deltas: `delta_inv_val`, `delta_y`, `delta_hp`, `delta_food`, `delta_sat`, `delta_slots`
- `chosen_by` (`goap` / `rule` / `nn` / `explore`), valid action mask, duration, policy_ver, world_id

LLM tool calls also emit `source=brain_expert` traces for expert imitation.

### Inspect data quality (no torch needed)

```bash
python3 ml/trace_stats.py --db telemetry.db
```

The script reports action coverage (all/positive), source/chosen_by distribution, reward/delta
averages, repeat-stagnation counts, and whether the data meets gate readiness.

## Train on Colab / GPU

Requirements: PyTorch + numpy (not needed locally; use `colab run --gpu T4` or upload the repo `ml/` dir).

```bash
# 1) Copy fresh telemetry (include -wal/-shm while agent is running)
gcloud compute scp 'moo-mc-server:/opt/moo-mc/agent-data/telemetry.db*' ./ 2>/dev/null

# 2) Train with world/time scope (writes policy_weights.bin + policy_meta.json beside out path)
python3 ml/train_colab.py ml/policy_weights.bin \
  --telemetry-db telemetry.db \
  --world-id w261231-2153

# 3) Deploy both files (hot reload checks mtime every 15s; or restart service)
gcloud compute scp ml/policy_weights.bin ml/policy_meta.json \
  moo-mc-server:/tmp/ --zone=asia-southeast1-b
gcloud compute ssh moo-mc-server --zone=asia-southeast1-b --command='
  sudo install -m 644 /tmp/policy_weights.bin /opt/moo-mc/agent-data/policy_weights.bin
  sudo install -m 644 /tmp/policy_meta.json /opt/moo-mc/agent-data/policy_meta.json
  sudo systemctl restart moo-agent
'
```

`policy_meta.json` is written with `enabled=false` until validation gates pass:

- real transitions >= 3000 (includes mined transitions from `tool_calls`, `pathfinds`, `struct_events`, `tasks`)
- validation transitions >= 400
- validation positive top-1 accuracy >= 55%
- at least 13/16 actions have >= 10 positive samples, and every action has >= 3 positive samples
- post-finetune simulator reward >= 1.05 with no catastrophic forgetting

Long-tail mining in `load_real_traces_sqlite` extracts:
- `smelt_iron`: successful `tool_calls use smelt` (deduped per 15s)
- `escape_surface`: successful underground-to-surface `pathfinds` (deduped per 20s)
- `bridge_gap`: completed bridge tasks + horizontal `pathfinds` that placed >=2 blocks (deduped per 15s)
- `repair_structure`: successful `struct_events` repair events
- `drop_clutter`: real auto/LLM drop outcomes (plus simulator replay in PPO)

Only after these pass should the model control local autonomous cruising; otherwise keep collecting
rule/expert traces and retrain.
