"use strict";
(() => {
  const get = id => document.getElementById(`qqbot-${id}`);
  const route = "/api/qqbot";
  const states = { unbound: "未绑定", offline: "已绑定，等待本机 Codex 就绪", connecting: "正在连接 QQ 网关", connected: "已连接", retrying: "连接异常，正在重试", error: "配置异常" };
  const scanStates = { starting: "正在向 QQ 开放平台请求二维码…", pending: "等待手机 QQ 扫码确认。不要分享此二维码。", bound: "扫码成功，已保存本机绑定。", expired: "二维码已过期，请重新生成。", failed: "扫码绑定失败。" };
  let busy = false;
  let loading = false;
  let generation = 0;
  let last;

  function render(data) {
    last = data;
    const status = data.status || {};
    const scan = data.scan || {};
    const active = ["starting", "pending"].includes(scan.state);
    get("status").textContent = states[status.state] || "状态未知";
    get("status").classList.toggle("connected", status.state === "connected");
    get("error").textContent = scan.error || status.error || "";
    get("app-id").hidden = !data.appId;
    get("app-id").textContent = data.appId ? `AppID：${data.appId}` : "";
    get("start").textContent = data.bound ? "重新扫码绑定" : "生成绑定二维码";
    get("start").disabled = busy || active;
    get("cancel").hidden = !active;
    get("cancel").disabled = busy;
    get("unbind").hidden = !data.bound;
    get("unbind").disabled = busy;
    get("scan").hidden = !scan.state;
    get("scan-status").textContent = scanStates[scan.state] || "";
    const qr = get("qr");
    if (scan.qr && scan.qr.startsWith("data:image/png;base64,")) {
      if (qr.getAttribute("src") !== scan.qr) qr.src = scan.qr;
      qr.hidden = false;
    } else {
      qr.hidden = true;
      qr.removeAttribute("src");
    }
    const link = get("scan-link");
    if (scan.url && scan.url.startsWith("https://q.qq.com/qqbot/openclaw/connect.html?")) {
      link.href = scan.url;
      link.hidden = false;
    } else {
      link.removeAttribute("href");
      link.hidden = true;
    }
  }

  async function refresh() {
    if (busy || loading || document.getElementById("settings-content").hidden || window.settingsNavigation.view !== "qqbot") return;
    const revision = generation;
    loading = true;
    try {
      const data = await api(route);
      if (generation === revision) render(data);
    } catch (error) {
      if (generation === revision) get("error").textContent = error.message;
    } finally { loading = false; }
  }

  async function action(path, method) {
    if (busy) return;
    generation++;
    busy = true;
    if (last) render(last);
    let message = "";
    try { last = await api(route + path, { method }); }
    catch (error) { message = error.message; }
    finally {
      busy = false;
      if (last) render(last);
      if (message) get("error").textContent = message;
    }
  }

  get("start").addEventListener("click", () => action("/scan", "POST"));
  get("cancel").addEventListener("click", () => action("/scan", "DELETE"));
  get("unbind").addEventListener("click", () => {
    if (confirm("移除此 Agent 保存的 QQ 机器人绑定？不会删除腾讯平台上的机器人。")) action("", "DELETE");
  });
  document.addEventListener("settings:view", event => { if (event.detail === "qqbot") refresh(); });
  setInterval(refresh, 2000);
})();
