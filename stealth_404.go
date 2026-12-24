package main

import (
	"net/http"
	stdpath "path"
	"strings"
	"sublink/api"

	"github.com/gin-gonic/gin"
)

const stealth404HTML = `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="robots" content="noindex, nofollow, noarchive">
<link rel="icon" href="data:,">
<title>404</title>
<style>
*,*::before,*::after{box-sizing:border-box}
html,body{margin:0;padding:0;width:100%;min-height:100vh;height:100dvh;overflow:hidden;background:#040507;user-select:none;-webkit-user-select:none;cursor:crosshair;-webkit-font-smoothing:antialiased;-moz-osx-font-smoothing:grayscale}
#eclipse{position:fixed;inset:0;width:100%;height:100%;display:block;z-index:1;pointer-events:none}
.stage{position:fixed;left:50%;top:48%;transform:translate(-50%,-50%);z-index:2;pointer-events:none;display:flex;align-items:center;justify-content:center}
.glyphs{display:flex;align-items:center;justify-content:center;gap:clamp(18px,2.8vw,40px)}
.digit{display:block;width:clamp(72px,9.4vw,120px);height:clamp(101px,13.2vw,168px);flex-shrink:0;overflow:visible;opacity:0.76;filter:none}
.slot{width:clamp(104px,13.6vw,172px);height:clamp(104px,13.6vw,172px);flex-shrink:0}
.caption{position:absolute;top:calc(100% + 44px);left:50%;transform:translateX(-50%);display:flex;flex-direction:column;align-items:center;gap:14px;pointer-events:none}
.hairline{width:44px;height:1px;background:linear-gradient(90deg,transparent,rgba(255,255,255,0.20),transparent)}
.status{font-family:ui-monospace,"SF Mono","JetBrains Mono",Menlo,Consolas,monospace;font-size:10px;font-weight:400;letter-spacing:0.52em;padding-left:0.52em;color:rgba(222,230,245,0.44);line-height:1;white-space:nowrap}
.perimeter{position:fixed;inset:clamp(16px,2.4vw,28px);border:1px solid rgba(255,255,255,0.038);pointer-events:none;z-index:3}
.xh{position:absolute;width:8px;height:8px}
.xh::before,.xh::after{content:"";position:absolute;background:rgba(255,255,255,0.18)}
.xh::before{left:0;right:0;top:3.5px;height:1px}
.xh::after{top:0;bottom:0;left:3.5px;width:1px}
.xh-tl{top:-4.5px;left:-4.5px}
.xh-tr{top:-4.5px;right:-4.5px}
.xh-bl{bottom:-4.5px;left:-4.5px}
.xh-br{bottom:-4.5px;right:-4.5px}
.meta{position:absolute;font-family:ui-monospace,"SF Mono","JetBrains Mono",Menlo,Consolas,monospace;font-size:10px;font-weight:400;line-height:1;white-space:nowrap}
.meta-tl{top:16px;left:18px;letter-spacing:0.34em;color:rgba(226,232,244,0.26)}
.meta-tr{top:16px;right:18px;display:flex;align-items:center;gap:8px;letter-spacing:0.24em;color:rgba(226,232,244,0.26)}
.dot{width:5px;height:5px;border-radius:50%;border:1px solid rgba(226,232,244,0.28);flex-shrink:0}
.ticks{position:absolute;bottom:16px;left:18px;display:flex;align-items:flex-end;gap:5px}
.ticks i{display:block;width:1px;background:rgba(255,255,255,0.14)}
.ticks i:nth-child(1){height:8px}
.ticks i:nth-child(2){height:5px}
.ticks i:nth-child(3){height:5px}
.meta-br{bottom:16px;right:18px;letter-spacing:0.2em;color:rgba(226,232,244,0.20);font-variant-numeric:tabular-nums}
.grain{position:fixed;inset:0;width:100%;height:100%;opacity:0.038;pointer-events:none;z-index:4}
</style>
</head>
<body>
<canvas id="eclipse" aria-hidden="true"></canvas>
<main class="stage" aria-label="404 Not Found">
<div class="glyphs" aria-hidden="true">
<svg id="n4L" class="digit" viewBox="0 0 100 140"><defs><linearGradient id="f4l" x1="100%" y1="0%" x2="0%" y2="0%"><stop offset="0%" stop-color="#E8F1FF" stop-opacity="0.068"/><stop offset="34%" stop-color="#C8DAF6" stop-opacity="0.018"/><stop offset="56%" stop-color="#A4B8DC" stop-opacity="0"/><stop offset="100%" stop-color="#A4B8DC" stop-opacity="0"/></linearGradient><linearGradient id="s4l" x1="100%" y1="0%" x2="0%" y2="0%"><stop offset="0%" stop-color="#F4F8FF" stop-opacity="0.62"/><stop offset="28%" stop-color="#DCE8FC" stop-opacity="0.30"/><stop offset="54%" stop-color="#BACAE6" stop-opacity="0.055"/><stop offset="72%" stop-color="#BACAE6" stop-opacity="0"/><stop offset="100%" stop-color="#BACAE6" stop-opacity="0"/></linearGradient></defs><path fill-rule="evenodd" d="M 64 12 L 12 92 L 12 102 L 62 102 L 62 130 L 73 130 L 73 102 L 90 102 L 90 92 L 73 92 L 73 12 Z M 62 31 L 62 92 L 23 92 Z" fill="url(#f4l)" stroke="url(#s4l)" stroke-width="1.15" vector-effect="non-scaling-stroke"/></svg>
<div class="slot" id="slot"></div>
<svg id="n4R" class="digit" viewBox="0 0 100 140"><defs><linearGradient id="f4r" x1="0%" y1="0%" x2="100%" y2="0%"><stop offset="0%" stop-color="#E8F1FF" stop-opacity="0.068"/><stop offset="34%" stop-color="#C8DAF6" stop-opacity="0.018"/><stop offset="56%" stop-color="#A4B8DC" stop-opacity="0"/><stop offset="100%" stop-color="#A4B8DC" stop-opacity="0"/></linearGradient><linearGradient id="s4r" x1="0%" y1="0%" x2="100%" y2="0%"><stop offset="0%" stop-color="#F4F8FF" stop-opacity="0.62"/><stop offset="28%" stop-color="#DCE8FC" stop-opacity="0.30"/><stop offset="54%" stop-color="#BACAE6" stop-opacity="0.055"/><stop offset="72%" stop-color="#BACAE6" stop-opacity="0"/><stop offset="100%" stop-color="#BACAE6" stop-opacity="0"/></linearGradient></defs><path fill-rule="evenodd" d="M 64 12 L 12 92 L 12 102 L 62 102 L 62 130 L 73 130 L 73 102 L 90 102 L 90 92 L 73 92 L 73 12 Z M 62 31 L 62 92 L 23 92 Z" fill="url(#f4r)" stroke="url(#s4r)" stroke-width="1.15" vector-effect="non-scaling-stroke"/></svg>
</div>
<div class="caption"><span class="hairline" aria-hidden="true"></span><span class="status">NOT FOUND</span></div>
</main>
<div class="perimeter" aria-hidden="true"><span class="xh xh-tl"></span><span class="xh xh-tr"></span><span class="xh xh-bl"></span><span class="xh xh-br"></span><span class="meta meta-tl">404 // NULL</span><span class="meta meta-tr"><span class="dot"></span><span>0x0194</span></span><span class="ticks"><i></i><i></i><i></i></span><span class="meta meta-br" id="deg">—</span></div>
<svg class="grain" aria-hidden="true"><filter id="gf"><feTurbulence type="fractalNoise" baseFrequency="0.82" numOctaves="3" stitchTiles="stitch"/></filter><rect width="100%" height="100%" filter="url(#gf)"/></svg>
<script>
(function(){
var cv=document.getElementById('eclipse'),slot=document.getElementById('slot'),degEl=document.getElementById('deg'),n4L=document.getElementById('n4L'),n4R=document.getElementById('n4R');
if(!cv||!cv.getContext)return;
var ctx=cv.getContext('2d');if(!ctx)return;
var mq=window.matchMedia?window.matchMedia('(prefers-reduced-motion: reduce)'):null;
var red=!!(mq&&mq.matches),TAU=Math.PI*2,REP=175,IDLE=3500,PMS=750,N=240;
var vw=window.innerWidth,vh=window.innerHeight,cx=vw*0.5,cy=vh*0.48,R=Math.max(48,Math.min(80,vw*0.064));
var lA=-Math.PI*0.25,tA=lA,pX=-9999,pY=-9999,pOn=false,lastM=-1e9,lastTxt='—',lastL='',lastR='',pulses=[],pts=[];
for(var i=0;i<N;i++){
var u=(i+0.5)/N,sA=Math.sin(i*12.9898+78.233)*43758.5453,rA=sA-Math.floor(sA);
var sB=Math.sin(i*39.3467+11.135)*24634.6345,rB=sB-Math.floor(sB);
var sz,al,hl;
if(rA<0.72){sz=0.95+rA*0.65;al=0.30+rB*0.26;hl=false;}
else if(rA<0.92){sz=1.45+(rA-0.72)*2.5;al=0.55+rB*0.25;hl=true;}
else{sz=2.0+(rA-0.92)*6.0;al=0.76+rB*0.18;hl=true;}
pts.push({u:u,a:(i*2.399963229728653)%TAU,w:(0.022+(1-Math.pow(u,0.85))*0.052)*(i%5===0?-0.65:1),s:sz,al:al,hl:hl,ph:rB*TAU,ox:0,oy:0,vx:0,vy:0});
}
function gs(g,a){for(var i=0;i<a.length;i+=2)g.addColorStop(a[i],a[i+1]);return g;}
function blade(hx,lx,hy0,hy1,grad){
ctx.beginPath();
ctx.moveTo(cx-hx,cy-hy1);ctx.lineTo(cx-lx,cy-hy0);ctx.lineTo(cx+lx,cy-hy0);ctx.lineTo(cx+hx,cy-hy1);
ctx.lineTo(cx+hx,cy+hy1);ctx.lineTo(cx+lx,cy+hy0);ctx.lineTo(cx-lx,cy+hy0);ctx.lineTo(cx-hx,cy+hy1);
ctx.closePath();ctx.fillStyle=grad;ctx.fill();
}
function glint(gx,pk,gr){
ctx.beginPath();ctx.arc(gx,cy,gr,0,TAU);
ctx.fillStyle=gs(ctx.createRadialGradient(gx,cy,0,gx,cy,gr),[0,'rgba(245,250,255,'+pk.toFixed(3)+')',0.3,'rgba(232,242,255,'+(pk*0.42).toFixed(3)+')',0.68,'rgba(205,224,255,'+(pk*0.1).toFixed(3)+')',1,'rgba(205,224,255,0)']);
ctx.fill();
}
function sync(){
vw=window.innerWidth;vh=window.innerHeight;
var dpr=Math.min(window.devicePixelRatio||1,2);
cv.width=Math.max(1,Math.round(vw*dpr));cv.height=Math.max(1,Math.round(vh*dpr));
cv.style.width=vw+'px';cv.style.height=vh+'px';
ctx.setTransform(dpr,0,0,dpr,0,0);
R=Math.max(48,Math.min(80,vw*0.064));
if(slot){var rc=slot.getBoundingClientRect();if(rc.width>0&&rc.height>0){cx=rc.left+rc.width*0.5;cy=rc.top+rc.height*0.5;return;}}
cx=vw*0.5;cy=vh*0.48;
}
function draw(now,dt){
ctx.clearRect(0,0,vw,vh);
var defl=pOn&&now-lastM<=IDLE;
if(!red){
if(defl){
var d=Math.atan2(Math.sin(tA-lA),Math.cos(tA-lA));
lA+=d*(1-Math.exp(-5.5*dt));
}else{
lA+=0.18*dt;tA=lA;
}
}
if(degEl){
var nt=!red&&defl?((((lA*180)/Math.PI)%360+360)%360).toFixed(1)+'\u00B0':'—';
if(nt!==lastTxt){lastTxt=nt;degEl.textContent=nt;}
}
var minD=R*1.06,maxR=Math.max(R*5.2,Math.hypot(vw,vh)*0.54),spanR=maxR-R*1.14;
for(var i=0;i<pts.length;i++){
var p=pts[i];if(!red)p.a+=p.w*dt;
var br=R*1.14+Math.pow(p.u,1.18)*spanR,hx=cx+Math.cos(p.a)*br,hy=cy+Math.sin(p.a)*br,px=hx+p.ox,py=hy+p.oy,repK=0;
if(!red){
var ax=-14*p.ox-6.5*p.vx,ay=-14*p.oy-6.5*p.vy;
if(pOn){
var dx=px-pX,dy=py-pY,dist=Math.hypot(dx,dy);
if(dist<REP){
repK=(REP-dist)/REP;var ac=repK*repK*3400;
ax+=(dist>0.001?dx/dist:Math.cos(p.a))*ac;ay+=(dist>0.001?dy/dist:Math.sin(p.a))*ac;
}
}
p.vx+=ax*dt;p.vy+=ay*dt;p.ox+=p.vx*dt;p.oy+=p.vy*dt;px=hx+p.ox;py=hy+p.oy;
var cdx=px-cx,cdy=py-cy,cd=Math.hypot(cdx,cdy);
if(cd>0.001&&cd<minD){var ps=minD/cd;px=cx+cdx*ps;py=cy+cdy*ps;p.ox=px-hx;p.oy=py-hy;}
}
var spd=Math.hypot(p.vx,p.vy),repB=Math.min(1,Math.max(repK*0.85,spd/180));
var tw=red?1:0.84+0.16*Math.sin(now*0.0018+p.ph);
var lit=0.78+0.30*Math.max(0,Math.cos(Math.atan2(py-cy,px-cx)-lA));
var fa=Math.min(0.96,p.al*tw*lit+repB*0.45);
if(!red&&repB>0.12&&spd>18){
ctx.beginPath();ctx.moveTo(px,py);ctx.lineTo(px-p.vx*0.032,py-p.vy*0.032);
ctx.lineWidth=1;ctx.strokeStyle='rgba(220,236,255,'+(repB*0.38).toFixed(3)+')';ctx.stroke();
}
if(p.hl||repK>0.08){
var hr=p.s*3.8;
ctx.beginPath();ctx.arc(px,py,hr,0,TAU);
ctx.fillStyle=gs(ctx.createRadialGradient(px,py,0,px,py,hr),[0,'rgba(196,220,255,'+(fa*0.28).toFixed(3)+')',0.45,'rgba(196,220,255,'+(fa*0.10).toFixed(3)+')',1,'rgba(196,220,255,0)']);
ctx.fill();
}
ctx.beginPath();ctx.arc(px,py,p.s,0,TAU);
ctx.fillStyle='rgba(236,244,255,'+fa.toFixed(3)+')';ctx.fill();
}
for(var j=pulses.length-1;j>=0;j--){
var pl=pulses[j],t=(now-pl.s)/PMS;
if(t>=1){pulses.splice(j,1);continue;}
ctx.beginPath();ctx.arc(pl.x,pl.y,6+(1-Math.pow(1-t,3))*140,0,TAU);ctx.lineWidth=1;
ctx.strokeStyle='rgba(220,232,250,'+(0.36*Math.pow(1-t,1.75)).toFixed(3)+')';ctx.stroke();
}
var hS=Math.max(R*1.5,Math.min(vw*0.46,620)),limbA=Math.min(0.42,R/hS);
ctx.save();ctx.translate(cx,cy);ctx.scale(1,16/hS);
ctx.beginPath();ctx.arc(0,0,hS,0,TAU);
ctx.fillStyle=gs(ctx.createRadialGradient(0,0,0,0,0,hS),[0,'rgba(186,212,255,0.24)',limbA,'rgba(186,212,255,0.24)',0.45,'rgba(170,198,248,0.09)',1,'rgba(170,198,248,0)']);
ctx.fill();ctx.restore();
var bH=hS*0.88,bLx=Math.min(R,bH*0.85),bL=Math.min(0.28,R/(2*bH)),bF=Math.min(0.45,Math.max(bL+0.04,(2.4*R)/(2*bH)));
blade(bH,bLx,3.2,0.6,gs(ctx.createLinearGradient(cx-bH,cy,cx+bH,cy),[0,'rgba(206,226,255,0)',0.5-bF,'rgba(206,226,255,0.16)',0.5-bL,'rgba(224,238,255,0.34)',0.5,'rgba(224,238,255,0.38)',0.5+bL,'rgba(224,238,255,0.34)',0.5+bF,'rgba(206,226,255,0.16)',1,'rgba(206,226,255,0)']));
blade(bH,bLx,1.6,0.32,gs(ctx.createLinearGradient(cx-bH,cy,cx+bH,cy),[0,'rgba(206,226,255,0)',0.5-bF,'rgba(206,226,255,0.28)',0.5-bL,'rgba(224,238,255,0.62)',0.5,'rgba(224,238,255,0.68)',0.5+bL,'rgba(224,238,255,0.62)',0.5+bF,'rgba(206,226,255,0.28)',1,'rgba(206,226,255,0)']));
var cH=hS*0.96,cL=Math.min(0.24,R/(2*cH)),cF=Math.min(0.36,Math.max(cL+0.04,(2.4*R)/(2*cH))),c7=Math.min(0.46,Math.max(cF+0.04,0.35));
ctx.fillStyle=gs(ctx.createLinearGradient(cx-cH,cy,cx+cH,cy),[0,'rgba(214,228,255,0)',0.5-c7,'rgba(214,228,255,0.18)',0.5-cF,'rgba(238,246,255,0.56)',0.5-cL,'rgba(252,254,255,0.96)',0.5,'rgba(255,255,255,0.98)',0.5+cL,'rgba(252,254,255,0.96)',0.5+cF,'rgba(238,246,255,0.56)',0.5+c7,'rgba(214,228,255,0.18)',1,'rgba(214,228,255,0)']);
ctx.fillRect(cx-cH,cy-0.8,cH*2,1.6);
var cA=Math.cos(lA),sA=Math.sin(lA),ox=cx+cA*R*0.22,oy=cy+sA*R*0.22,ix=cx+cA*R*0.08,iy=cy+sA*R*0.08;
ctx.beginPath();ctx.arc(ox,oy,R*2.15,0,TAU);
ctx.fillStyle=gs(ctx.createRadialGradient(ox,oy,R*0.72,ox,oy,R*2.15),[0,'rgba(222,232,250,0.18)',0.28,'rgba(196,212,238,0.085)',0.62,'rgba(170,190,224,0.022)',1,'rgba(170,190,224,0)']);
ctx.fill();
ctx.beginPath();ctx.arc(ix,iy,R*1.32,0,TAU);
ctx.fillStyle=gs(ctx.createRadialGradient(ix,iy,R*0.9,ix,iy,R*1.32),[0,'rgba(240,246,255,0.28)',0.45,'rgba(214,228,252,0.075)',1,'rgba(214,228,252,0)']);
ctx.fill();
ctx.beginPath();ctx.arc(cx,cy,R,0,TAU);ctx.fillStyle='#030406';ctx.fill();
ctx.beginPath();ctx.arc(cx,cy,R,0,TAU);ctx.lineWidth=1;ctx.strokeStyle='rgba(220,230,248,0.055)';ctx.stroke();
ctx.beginPath();ctx.arc(cx,cy,R,0,TAU);ctx.lineWidth=1.25;
ctx.strokeStyle=gs(ctx.createLinearGradient(cx+cA*R,cy+sA*R,cx-cA*R,cy-sA*R),[0,'rgba(246,250,255,0.94)',0.15,'rgba(228,238,255,0.56)',0.36,'rgba(204,218,242,0.14)',0.56,'rgba(190,206,232,0.02)',0.74,'rgba(190,206,232,0)',1,'rgba(190,206,232,0)']);
ctx.stroke();
ctx.beginPath();ctx.arc(cx,cy,R+0.6,lA-0.62,lA+0.62);ctx.lineWidth=2.4;
ctx.strokeStyle=gs(ctx.createLinearGradient(cx+cA*R,cy+sA*R,cx+cA*R*0.25,cy+sA*R*0.25),[0,'rgba(244,249,255,0.28)',1,'rgba(244,249,255,0)']);
ctx.stroke();
var lB=Math.max(0,-cA),rB=Math.max(0,cA),gR=R*0.26;
glint(cx-R,0.55+0.3*lB,gR);
glint(cx+R,0.55+0.3*rB,gR);
if(n4L){
var kL=lB.toFixed(2);
if(kL!==lastL){lastL=kL;n4L.style.opacity=(0.64+0.26*lB).toFixed(3);}
}
if(n4R){
var kR=rB.toFixed(2);
if(kR!==lastR){lastR=kR;n4R.style.opacity=(0.64+0.26*rB).toFixed(3);}
}
}
var raf=0,lastT=performance.now();
function tick(now){raf=0;if(document.hidden||red)return;var dt=Math.min(0.05,Math.max(0.001,(now-lastT)/1000));lastT=now;draw(now,dt);raf=window.requestAnimationFrame(tick);}
function start(){if(red){draw(performance.now(),0);return;}if(!raf&&!document.hidden){lastT=performance.now();raf=window.requestAnimationFrame(tick);}}
function stop(){if(raf){window.cancelAnimationFrame(raf);raf=0;}}
sync();start();
window.addEventListener('resize',function(){sync();if(red)draw(performance.now(),0);});
window.addEventListener('pointermove',function(e){pX=e.clientX;pY=e.clientY;pOn=true;lastM=performance.now();tA=Math.atan2(cy-pY,cx-pX);},{passive:true});
window.addEventListener('pointerdown',function(e){pX=e.clientX;pY=e.clientY;pOn=true;lastM=performance.now();tA=Math.atan2(cy-pY,cx-pX);if(!red){pulses.push({x:e.clientX,y:e.clientY,s:performance.now()});if(pulses.length>8)pulses.shift();}},{passive:true});
document.addEventListener('pointerleave',function(){pOn=false;},{passive:true});
window.addEventListener('blur',function(){pOn=false;});
document.addEventListener('visibilitychange',function(){if(document.hidden)stop();else start();});
if(mq&&mq.addEventListener)mq.addEventListener('change',function(e){red=e.matches;stop();start();});
})();
</script>
</body>
</html>
`

var stealth404HTMLBytes = []byte(stealth404HTML)

// serveStealth404HTML returns an authentic HTTP 404 standalone Obsidian Eclipse
// monolith page with anti-indexing and no-store headers, leaking zero SPA
// bundles, external assets, or application branding.
func serveStealth404HTML(c *gin.Context) {
	c.Header("Cache-Control", "no-store, no-cache, must-revalidate")
	c.Header("Pragma", "no-cache")
	c.Header("X-Robots-Tag", api.RobotsNoIndexHeader)
	c.Header("X-Content-Type-Options", "nosniff")
	if c.Request != nil && c.Request.Method == http.MethodHead {
		c.Header("Content-Type", "text/html; charset=utf-8")
		c.Status(http.StatusNotFound)
		c.Writer.WriteHeaderNow()
		return
	}
	c.Data(http.StatusNotFound, "text/html; charset=utf-8", stealth404HTMLBytes)
}

func normalizeStealthWebBasePath(webBasePath string) string {
	base := strings.TrimSpace(webBasePath)
	if base == "" {
		return ""
	}
	if !strings.HasPrefix(base, "/") {
		base = "/" + base
	}
	base = strings.TrimRight(base, "/")
	if base == "" {
		return ""
	}
	return base
}

func isAllowedAdminRelativePath(cleanPath string) bool {
	prefixRoutes := []string{
		"/admin",
		"/dashboard",
		"/subscription",
		"/system",
	}
	for _, prefix := range prefixRoutes {
		if cleanPath == prefix || strings.HasPrefix(cleanPath, prefix+"/") {
			return true
		}
	}

	exactRoutes := []string{
		"/login",
		"/script",
		"/accesskey",
		"/settings",
	}
	for _, route := range exactRoutes {
		if cleanPath == route {
			return true
		}
	}

	return false
}

// isAllowedAdminSPAPath reports whether reqPath is permitted to fall back to
// the SPA index.html. Bare root (/), /index.html, /portal, and unknown probed
// paths are rejected so they receive the standalone Stealth 404 response.
func isAllowedAdminSPAPath(reqPath string, webBasePath string) bool {
	if reqPath == "" || !strings.HasPrefix(reqPath, "/") {
		return false
	}
	cleanPath := stdpath.Clean(reqPath)
	base := normalizeStealthWebBasePath(webBasePath)

	if base != "" {
		if cleanPath == base {
			return true
		}
		if !strings.HasPrefix(cleanPath, base+"/") {
			return false
		}
		subPath := strings.TrimPrefix(cleanPath, base)
		return isAllowedAdminRelativePath(subPath)
	}

	return isAllowedAdminRelativePath(cleanPath)
}
