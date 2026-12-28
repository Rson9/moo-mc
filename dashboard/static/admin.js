(() => {
  const STORAGE_KEY = "moo_admin_pw";

  const $btnOpen = document.getElementById("btnAdmin");
  const $backdrop = document.getElementById("adminModal");
  const $btnClose = document.getElementById("adminClose");
  const $lockView = document.getElementById("adminLockView");
  const $formView = document.getElementById("adminFormView");
  const $pwInput = document.getElementById("adminPasswordInput");
  const $btnUnlock = document.getElementById("adminUnlockBtn");
  const $lockErr = document.getElementById("adminLockErr");
  const $status = document.getElementById("adminStatus");

  const $model = document.getElementById("cfgModel");
  const $modelList = document.getElementById("cfgModelPresets");
  const $effort = document.getElementById("cfgEffort");
  const $maxCtx = document.getElementById("cfgMaxCtx");
  const $idleThrottle = document.getElementById("cfgIdleThrottle");
  const $idleMin = document.getElementById("cfgIdleMin");
  const $idleMax = document.getElementById("cfgIdleMax");
  const $thinkSec = document.getElementById("cfgThinkSec");
  const $paused = document.getElementById("cfgPaused");
  const $goal = document.getElementById("cfgGoal");
  const $btnSave = document.getElementById("adminSaveBtn");
  const $btnAlertTest = document.getElementById("adminAlertTestBtn");
  const $btnLogout = document.getElementById("adminLogoutBtn");

  if (!$btnOpen || !$backdrop) return;

  let currentPw = sessionStorage.getItem(STORAGE_KEY) || "";

  function setStatus(text, isError) {
    $status.textContent = text || "";
    $status.style.color = isError ? "#fca5a5" : "#86efac";
  }

  function showLock(errMsg) {
    $lockView.style.display = "block";
    $formView.style.display = "none";
    $lockErr.textContent = errMsg || "";
    setTimeout(() => $pwInput && $pwInput.focus(), 50);
  }

  function showForm() {
    $lockView.style.display = "none";
    $formView.style.display = "block";
    setStatus("", false);
  }

  async function loadConfig(pw) {
    const res = await fetch("/api/admin/config", {
      method: "GET",
      headers: { "X-Admin-Password": pw },
      cache: "no-store",
    });
    if (res.status === 401) {
      sessionStorage.removeItem(STORAGE_KEY);
      currentPw = "";
      showLock("密码错误，请重试");
      return false;
    }
    if (res.status === 429) {
      showLock("尝试次数过多，请 5 分钟后再试");
      return false;
    }
    if (res.status === 503) {
      showLock("服务端未配置 ADMIN_PASSWORD");
      return false;
    }
    if (!res.ok) {
      showLock("请求失败 (HTTP " + res.status + ")");
      return false;
    }
    const data = await res.json();
    const c = data.config || {};
    if (Array.isArray(data.modelPresets) && $modelList) {
      $modelList.innerHTML = "";
      for (const m of data.modelPresets) {
        const opt = document.createElement("option");
        opt.value = m;
        $modelList.appendChild(opt);
      }
    }
    $model.value = c.model || "";
    $effort.value = c.reasoning_effort || "high";
    $maxCtx.value = c.max_context_tokens || 400000;
    $idleThrottle.checked = !!c.idle_throttle;
    $idleMin.value = c.idle_min_sec ?? 15;
    $idleMax.value = c.idle_max_sec ?? 35;
    $thinkSec.value = c.think_interval_sec ?? 0;
    $paused.checked = !!c.paused;
    $goal.value = c.goal || "";
    if ($btnAlertTest) {
      $btnAlertTest.disabled = !data.alertEnabled;
      $btnAlertTest.title = data.alertEnabled ? "发送测试邮件验证 SMTP" : "服务端未配置 SMTP 告警";
    }
    showForm();
    return true;
  }

  async function openModal() {
    $backdrop.classList.add("open");
    if (currentPw) {
      await loadConfig(currentPw);
    } else {
      showLock("");
    }
  }

  function closeModal() {
    $backdrop.classList.remove("open");
  }

  async function unlock() {
    const pw = ($pwInput.value || "").trim();
    if (!pw) {
      $lockErr.textContent = "请输入管理员密码";
      return;
    }
    $btnUnlock.disabled = true;
    $lockErr.textContent = "验证中...";
    try {
      const ok = await loadConfig(pw);
      if (ok) {
        currentPw = pw;
        sessionStorage.setItem(STORAGE_KEY, pw);
        $pwInput.value = "";
      }
    } catch (e) {
      $lockErr.textContent = "网络异常: " + (e && e.message ? e.message : e);
    } finally {
      $btnUnlock.disabled = false;
    }
  }

  async function saveConfig() {
    if (!currentPw) {
      showLock("会话已锁定，请重新输入密码");
      return;
    }
    $btnSave.disabled = true;
    setStatus("保存中...", false);
    const payload = {
      model: ($model.value || "").trim(),
      reasoning_effort: $effort.value,
      max_context_tokens: parseInt($maxCtx.value, 10) || 400000,
      idle_throttle: !!$idleThrottle.checked,
      idle_min_sec: parseInt($idleMin.value, 10) || 15,
      idle_max_sec: parseInt($idleMax.value, 10) || 35,
      think_interval_sec: parseInt($thinkSec.value, 10) || 0,
      paused: !!$paused.checked,
      goal: $goal.value || "",
      wake_now: !$paused.checked,
    };
    try {
      const res = await fetch("/api/admin/config", {
        method: "POST",
        headers: {
          "Content-Type": "application/json",
          "X-Admin-Password": currentPw,
        },
        body: JSON.stringify(payload),
      });
      if (res.status === 401) {
        sessionStorage.removeItem(STORAGE_KEY);
        currentPw = "";
        showLock("密码已失效，请重新输入");
        return;
      }
      const data = await res.json().catch(() => ({}));
      if (!res.ok || !data.ok) {
        setStatus("保存失败: " + (data.error || res.status), true);
        return;
      }
      setStatus("已保存并热生效（无需重启）", false);
    } catch (e) {
      setStatus("网络异常: " + (e && e.message ? e.message : e), true);
    } finally {
      $btnSave.disabled = false;
    }
  }

  async function sendAlertTest() {
    if (!currentPw) return;
    $btnAlertTest.disabled = true;
    setStatus("正在发送测试告警邮件...", false);
    try {
      const res = await fetch("/api/admin/alert-test", {
        method: "POST",
        headers: { "X-Admin-Password": currentPw },
      });
      const data = await res.json().catch(() => ({}));
      if (!res.ok || !data.ok) {
        setStatus("发信失败: " + (data.error || res.status), true);
      } else {
        setStatus("测试告警邮件已发送，请查收邮箱", false);
      }
    } catch (e) {
      setStatus("网络异常: " + (e && e.message ? e.message : e), true);
    } finally {
      $btnAlertTest.disabled = false;
    }
  }

  $btnOpen.addEventListener("click", openModal);
  $btnClose.addEventListener("click", closeModal);
  $backdrop.addEventListener("click", (e) => {
    if (e.target === $backdrop) closeModal();
  });
  document.addEventListener("keydown", (e) => {
    if (e.key === "Escape" && $backdrop.classList.contains("open")) {
      closeModal();
    }
  });
  $btnUnlock.addEventListener("click", unlock);
  $pwInput.addEventListener("keydown", (e) => {
    if (e.key === "Enter") unlock();
  });
  $btnSave.addEventListener("click", saveConfig);
  if ($btnAlertTest) $btnAlertTest.addEventListener("click", sendAlertTest);
  $btnLogout.addEventListener("click", () => {
    sessionStorage.removeItem(STORAGE_KEY);
    currentPw = "";
    showLock("已锁定");
  });
})();
