package render

import "github.com/momja/Jigsmith/internal/messages"

// The caller gets a private response port. The host chooses the URL and
// credentials and checks that this is still the active document.
var actionBridgeScript = messages.ExpandScript(messages.EnglishUS, actionBridgeSource)

const actionBridgeSource = `
  if (window.parent !== window && ARTIFACT_CHANNEL) {
    window.jigsmith.actions = {
      call: function(name, args) {
        return new Promise(function(resolve, reject) {
          var ports = new MessageChannel();
          var timeout = 35000;
          var deadline = Date.now() + timeout;
          var timer = setTimeout(function() {
            ports.port1.postMessage({ cancel: true });
            ports.port1.close();
            reject(new Error(__JIGSMITH_MESSAGE__("runtime.actions.timedOut")));
          }, timeout);
          ports.port1.onmessage = function(event) {
            clearTimeout(timer);
            ports.port1.close();
            var reply = event.data;
            if (reply.committed === true) resolve(reply);
            else reject(Object.assign(new Error(reply.error || __JIGSMITH_MESSAGE__("runtime.actions.unconfirmed")), reply));
          };
          window.parent.postMessage({ __avAction: true, artifactId: ARTIFACT_ID,
            version: VERSION_SEQ, channel: ARTIFACT_CHANNEL, shared: %SHARED_STATE%,
            deadline: deadline, name: name, arguments: args },
            API_ORIGIN, [ports.port2]);
        });
      }
    };
  }
`
