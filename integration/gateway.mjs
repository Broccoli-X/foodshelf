// UGOS serves the web assets and authenticates /api on the app's own origin.
// The standalone loopback preview has its own explicit server-side -dev gate.
const preview = ["localhost", "127.0.0.1", "[::1]"].includes(location.hostname) && window.parent === window;
let sessionToken;

async function desktopToken() {
  const [{ default: core }, { default: desktop }] = await Promise.all([
    import("@ugreen-nas/core"),
    import("@ugreen-nas/core/cloudWindow"),
  ]);
  await core.init();
  const { third_token: token } = await desktop.useCapacity("getThirdToken");
  if (!token) throw new Error("未取得绿联云登录状态，请从 NAS 桌面重新打开应用。");
  return token;
}

async function getToken() {
  if (!sessionToken) {
    let timer;
    sessionToken = Promise.race([
      desktopToken(),
      new Promise((_, reject) => {
        timer = setTimeout(() => reject(new Error("等待绿联云登录超时，请重新打开应用。")), 10000);
      }),
    ]).finally(() => clearTimeout(timer)).catch(error => {
      sessionToken = undefined;
      throw error;
    });
  }
  return sessionToken;
}

window.foodAPI = async function foodAPI(path, options = {}) {
  const route = String(path).replace(/^\//, "");
  if (!route.startsWith("api/") || route.includes("..") || route.includes("\\")) {
    throw new Error("无效的接口地址");
  }
  const url = new URL(route, preview ? document.baseURI : location.origin + "/");
  if (url.origin !== location.origin) throw new Error("无效的接口地址");
  const headers = new Headers(options.headers);
  const send = () => fetch(url, { ...options, headers, credentials: "same-origin", redirect: "error" });
  if (preview) return send();
  headers.set("Ugreen-Ttk", await getToken());
  let response = await send();
  if (response.status === 401) {
    sessionToken = undefined;
    headers.set("Ugreen-Ttk", await getToken());
    response = await send();
  }
  return response;
};
