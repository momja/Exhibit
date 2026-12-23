package render

import (
	"encoding/base64"
	"fmt"
	"html"

	"github.com/momja/Jigsmith/internal/artifacticon"
	"github.com/momja/Jigsmith/internal/messages"
	"github.com/momja/Jigsmith/internal/portableui"
	"github.com/momja/Jigsmith/internal/store"
)

// JigsmithProductOrigin is the single destination for anonymous-share attribution.
const JigsmithProductOrigin = "https://app.jigsmith.io"

// attributedShare gives viewport-based tools their own reduced viewport. srcdoc
// inherits the response CSP; the child also has an explicit opaque sandbox.
// Artifact code never shares the bar's DOM. Eligible public shares may request
// same-context navigation; the wrapper has no app credentials or capabilities.
//
// The bar is Jigsmith's chrome, not the artifact's, so it wears the document's
// resolved look — the artifact override, then its owner's library default.
// Inlining the look's token block keeps one palette for the frame and the bar;
// the artifact's structural vocabulary is deliberately absent, because no
// artifact layout rule applies to this wrapper. The look class on <html> is
// what scopes those tokens and nothing else.
func (rd *Renderer) attributedShare(body string, a *store.Artifact, meta, look string, navigationAllowed bool) string {
	navigation := ""
	if navigationAllowed {
		navigation = `<script>
 // Only the approved child may spend live browser activation to navigate this
 // public share context. This grants no app API, popup or embedding-host authority.
 const tool=document.querySelector('iframe');
 addEventListener('message',event=>{
   if(event.source!==tool.contentWindow||event.origin!=='null')return;
   const data=event.data;
   if(!data||data.jigsmithPublicNavigate!==true||typeof data.url!=='string')return;
   if(!navigator.userActivation||!navigator.userActivation.isActive)return;
   if(data.url.length>8192||data.url.trim()!==data.url)return;
   let destination;try{destination=new URL(data.url)}catch{return}
   if(!['https:','http:'].includes(destination.protocol)||!destination.hostname||destination.username||destination.password)return;
   location.assign(destination.href);
 });
 </script>`
	}
	// Let synchronous artifact handlers cancel before preventing native child
	// navigation. Register each bubble tail from the preceding target's tail,
	// so later document/window handlers (including ones added below) run first.
	body = prependToHead(body, fmt.Sprintf(`<script>
 document.addEventListener('click',event=>{
   const anchor=event.target.closest&&event.target.closest('a');
   if(!anchor||anchor.hasAttribute('download')||event.defaultPrevented||event.button!==0)return;
   const raw=anchor.getAttribute('href')??anchor.getAttributeNS('http://www.w3.org/1999/xlink','href');
   if(raw===null||raw.startsWith('#'))return;
   let destination;try{destination=new URL(raw,document.baseURI)}catch{return}
   if(!['https:','http:'].includes(destination.protocol))return;
   if(!%t||!event.isTrusted||event.ctrlKey||event.metaKey||event.shiftKey||event.altKey||destination.username||destination.password){event.preventDefault();return}
   const path=event.composedPath();
   const removals=[];
   const cleanup=()=>{for(const remove of removals)remove()};
   // These listeners belong to this event, not a reentrant click. A task also
   // removes tails skipped by stopImmediatePropagation or early capture stops.
   const listen=(node,callback,capture=false)=>{
     const listener=observed=>{
       if(observed!==event)return;
       node.removeEventListener('click',listener,capture);
       callback();
     };
     node.addEventListener('click',listener,capture);
     removals.push(()=>node.removeEventListener('click',listener,capture));
   };
   const finish=()=>{
     const canceled=event.defaultPrevented;
     event.preventDefault();
     cleanup();
     if(!canceled)setTimeout(()=>{
       // The wrapper independently checks activation and this exact child.
       parent.postMessage({jigsmithPublicNavigate:true,url:destination.href},'*');
     },0);
   };
   const bubbleTail=index=>listen(path[index],()=>{
     if(event.cancelBubble||index===path.length-1)finish();
     else bubbleTail(index+1);
   });
   // The target capture tail runs after existing target capture handlers and
   // appends its bubble tail after any handlers they installed for this click.
   listen(event.target,()=>{
     if(event.cancelBubble)finish();
     else bubbleTail(path.indexOf(event.target));
   },true);
   setTimeout(cleanup,0);
 },true);
 </script>`, navigationAllowed))

	// Opaque cross-origin frames do not consistently honor native autofocus.
	// Wait until the wrapper has focused the child, and never reclaim focus if
	// the viewer has already reached the attribution link.
	body = prependToHead(body, `<script>
 function focusInitialControl(){
   if(document.activeElement===document.body){
     const initial=document.querySelector('[autofocus]');
     if(initial)initial.focus();
   }
 }
 function scheduleInitialFocus(){
   requestAnimationFrame(()=>{if(document.hasFocus())focusInitialControl()});
 }
 addEventListener('load',scheduleInitialFocus,{once:true});
 addEventListener('focus',scheduleInitialFocus,{once:true});
 // srcdoc resolves fragment anchors against the outer share URL. Keep these
 // scrolls inside the tool instead of navigating away or requesting an app host.
 document.addEventListener('click',event=>{
   const anchor=event.target.closest&&event.target.closest('a');
   if(!anchor||event.defaultPrevented||event.button!==0||event.ctrlKey||event.metaKey||event.shiftKey||event.altKey)return;
   const href=anchor.getAttribute('href')??anchor.getAttributeNS('http://www.w3.org/1999/xlink','href');
   if(href===null||!href.startsWith('#'))return;
   event.preventDefault();
   if(href==='#'){scrollTo(0,0);return}
   let id;try{id=decodeURIComponent(href.slice(1))}catch{return}
   const target=document.getElementById(id)||document.getElementsByName(id)[0];
   if(target)target.scrollIntoView();
 });
 </script>`)
	mark := "data:image/svg+xml;base64," + base64.StdEncoding.EncodeToString([]byte(rd.cfg.FaviconSVG))
	// The frame keeps its neutral backing for transparent author documents.
	// Only Jigsmith-owned chrome takes the artifact palette.
	chrome := portableui.Chrome(look)
	loc := messages.EnglishUS // a share has no reader's request locale yet
	return fmt.Sprintf(`<!doctype html><html lang="%s" class="%s" data-look="%s"><head>%s<meta charset="utf-8"><meta name="theme-color" media="(prefers-color-scheme: light)" content="%s"><meta name="theme-color" media="(prefers-color-scheme: dark)" content="%s"><meta name="viewport" content="width=device-width,initial-scale=1"><title>%s</title><link rel="icon" href="%s"><style>%s
 :root{color-scheme:light dark;font:12px/1.4 system-ui,sans-serif;background:var(--ex-surface);color:var(--ex-ink)}
 *{box-sizing:border-box}html,body{margin:0;width:100%%;height:100%%;overflow:hidden}
 body{display:grid;grid-template-rows:36px minmax(0,1fr);background:var(--ex-surface)}
 header{display:flex;align-items:center;justify-content:center;border-bottom:1px solid var(--ex-border);background:var(--ex-surface)}
 a{display:inline-flex;gap:7px;align-items:center;color:inherit;text-decoration:none;padding:4px 8px;border-radius:4px}
 a[href]{text-decoration:underline;text-underline-offset:2px}a:focus-visible{outline:2px solid var(--ex-focus);outline-offset:1px}
 img{width:16px;height:20px;object-fit:contain}iframe{display:block;border:0;width:100%%;height:100%%;min-height:0;background:#fff}
 @media(prefers-color-scheme:dark){iframe{background:#17191e}}
 </style></head><body><header aria-label="%s"><a id="jigsmith-attribution" href="%s" rel="noreferrer"><img src="%s" alt="">%s</a></header><iframe title="%s" sandbox="allow-scripts allow-forms" allow="fullscreen *; clipboard-write *" onload="if(window.top===window&&(document.activeElement===document.body||document.activeElement===this)){this.focus()}" srcdoc="%s"></iframe><script>
 if(window.self!==window.top){const a=document.getElementById('jigsmith-attribution');a.removeAttribute('href');a.title=%s;}
 </script>%s</body></html>`, loc, portableui.Class, html.EscapeString(look), meta, chrome.Light, chrome.Dark, html.EscapeString(a.Title), artifacticon.DataURI(a.Tags), portableui.LookTokens(look), html.EscapeString(messages.Text(loc, "runtime.render.attribution.label")), JigsmithProductOrigin, mark, html.EscapeString(messages.Text(loc, "runtime.render.attribution.madeWith")), html.EscapeString(a.Title), html.EscapeString(body), messages.ScriptLiteral(loc, "runtime.render.attribution.openShare"), navigation)
}
