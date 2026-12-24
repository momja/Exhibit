// The host pins messages to its only opaque artifact frame. Response bytes are
// returned only through postMessage; they are never parsed into this document.
const frame = document.getElementById("jigsmith-app");
const csrf = __JIGSMITH_CSRF__;
addEventListener("message", async event => {
  if (event.source !== frame.contentWindow || !event.data || typeof event.data.id !== "string") return;
  const message = event.data;
  let path, body, method = "POST";
  if (message.type === "jigsmith:local:relay") { path = "/__jigsmith/relay"; body = message.request; }
  else if (message.type === "jigsmith:local:state") { path = "/__jigsmith/state"; body = message.operation; }
  else if (message.type === "jigsmith:local:connections") { path = "/__jigsmith/connections"; method = "GET"; }
  else return;
  try {
    const response = await fetch(path, {method, headers:{"Content-Type":"application/json", "X-Jigsmith-CSRF":csrf}, body:method === "POST" ? JSON.stringify(body) : undefined});
    const result = response.status === 204 ? null : await response.json();
    if (result?.reload) frame.src = "/__jigsmith/render?policy=" + Date.now();
    if (!response.ok) throw new Error(result.error || __JIGSMITH_MESSAGE__("runtime.bundle.host.theLocalRequestFailed"));
    frame.contentWindow.postMessage({type:"jigsmith:local:reply", id:message.id, result}, "*");
  } catch (error) {
    frame.contentWindow.postMessage({type:"jigsmith:local:reply", id:message.id, error:String(error.message || error)}, "*");
  }
});
