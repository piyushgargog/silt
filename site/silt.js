const $ = s => document.querySelector(s)
const base = new URL('.',document.currentScript.src)
const canvas = $('canvas')
if(canvas){
  function draw(){
    const w=canvas.clientWidth,h=canvas.clientHeight,d=Math.min(devicePixelRatio,2)
    if(!w||!h)return
    canvas.width=w*d;canvas.height=h*d
    const ctx=canvas.getContext('2d')
    ctx.scale(w*d/600,h*d/500)
    const {sin,cos,exp}=Math
    const peak=(u,v)=>exp(-(u*u+v*v))
    function y(x,z){
      return 215+z*2.35-165*peak((x-395+z*.6)/89,(z-26)/26)
        -109*peak((x-203+z*.28)/85,(z-52)/30)
        -87*peak((x-519)/98,(z-72)/28)
        +14*sin(x*.025+z*.03)+7*cos(x*.045+z*.06)+15*cos(x*.012-z*.115)
    }
    for(let z=0;z<122;z++){
      ctx.beginPath()
      for(let x=0;x<=600;x+=3)ctx.lineTo(x,y(x,z))
      ctx.lineTo(600,540);ctx.lineTo(0,540);ctx.closePath()
      ctx.fillStyle='#0a0d0d';ctx.fill()
      ctx.fillStyle='rgba(193,250,124,'+(.38+.5*(1-z/122))+')'
      for(let x=(z%2)*2;x<600;x+=4){
        const v=y(x,z)
        ctx.fillRect(x,v,1.6,1.6)
      }
      if(z%10===0){
        ctx.strokeStyle='#a4ef774f';ctx.lineWidth=.85;ctx.stroke()
      }
    }
    for(const [x,z] of [[105,65],[195,48],[390,24]]){
      const v=y(x,z)
      ctx.fillStyle='#cbff8e';ctx.fillRect(x-3,v-3,7,7)
      ctx.fillRect(x,v-40,1,40)
      ctx.strokeStyle='#bffd82';ctx.strokeRect(x-7.5,v-7.5,15,15)
    }
  }
  new ResizeObserver(draw).observe(canvas)
  function tabs(selector,cb){
    const items=[...document.querySelectorAll(selector+' button')]
    items.forEach((el,i)=>el.onclick=()=>{
      items.forEach(b=>b.setAttribute('aria-pressed',b===el))
      cb(i)
    })
  }
  tabs('.intro .modes',i=>{
    Array.from($('#setup').children).forEach((panel,j)=>panel.hidden=i!==j)
  })
  const states=document.querySelectorAll('.task span')
  let done=false,mode=0
  function renderExample(){
    const next=done?'T2':'T1'
    states[0].textContent=done?'done':'ready'
    states[1].textContent=done?'ready':'blocked'
    $('#toggle').textContent=done?'Reset example ↺':'Mark T1 done →'
    $('#toggle').setAttribute('aria-pressed',done)
    const task={id:next,title:done?'Review the guide':'Write the migration guide',status:'ready',score:done?0:2.5,reasons:done?null:['unblocks-1'],priority:'normal'}
    const data=mode?{Runs:null,Ready:[next],Pending:null,Completed:null,Exhausted:null,Blocked:done?null:['T2'],Recovered:null}:[task]
    $('#cmd').textContent='siltpm '+(mode?'orchestrate':'ready')+' --json'
    $('#response').textContent=JSON.stringify({data,ok:true,schema:1},null,2)
  }
  $('#toggle').onclick=()=>{done=!done;renderExample()}
  tabs('.simulation .modes',i=>{mode=i;renderExample()})
  renderExample()
  tabs('.tabs',i=>$('#install code').textContent=['npm install -g siltpm','irm https://piyushgargog.github.io/silt/install.ps1 | iex','curl -fsSL https://piyushgargog.github.io/silt/install.sh | sh','pipx install siltpm','brew install piyushgargog/tap/siltpm'][i])
}
document.querySelectorAll('article pre>code, #install pre>code, #setup pre>code').forEach(el=>{
  const btn=document.createElement('button')
  btn.className='copy';btn.textContent='Copy'
  btn.onclick=async()=>{
    try{await navigator.clipboard.writeText(el.textContent.trimEnd());btn.textContent='Copied'}
    catch{const range=document.createRange();range.selectNodeContents(el);getSelection().removeAllRanges();getSelection().addRange(range);btn.textContent='Selected'}
    setTimeout(()=>btn.textContent='Copy',1800)
  }
  el.closest('article') ? el.before(btn) : el.after(btn)
})
let index
const dialog=$('dialog'),input=$('dialog input'),results=$('#results')
function render(){
  if(!index)return
  const words=input.value.toLowerCase().trim().split(/\s+/)
  results.replaceChildren()
  const score=r=>words.reduce((n,w)=>n+Number(r[1].toLowerCase().includes(w)),0)
  for(const [href,title,body] of index.filter(r=>words.every(w=>r.join(' ').toLowerCase().includes(w))).sort((a,b)=>score(b)-score(a)).slice(0,16)){
    const link=document.createElement('a'),s=document.createElement('small')
    link.href=new URL(href,base);link.textContent=title
    const start=Math.max(0,body.toLowerCase().indexOf(words[0])-28)
    s.textContent=body.slice(start,start+105)
    link.append(s);link.onclick=()=>dialog.close();results.append(link)
  }
  if(!results.children.length)results.textContent='No matches. Try a task ID format or command name.'
}
$('#search').onclick=async()=>{
  dialog.showModal();input.select()
  if(!index){
    results.textContent='Loading guides…'
    try{index=await (await fetch(new URL('search.json',base))).json()}
    catch{results.textContent='Search unavailable. Open Docs to browse the guides.'}
  }
  render()
}
input.oninput=render
input.onkeydown=e=>{if(e.key==='Enter'){e.preventDefault();results.querySelector('a')?.click()}}
document.addEventListener('keydown',e=>{
  if(!dialog.open&&(e.key==='/'||((e.ctrlKey||e.metaKey)&&e.key==='k'))){e.preventDefault();$('#search').click()}
})
dialog.onclick=e=>{if(e.target===dialog)dialog.close()}

const guide=$('#copyGuide')
if(guide){
  guide.onclick=async()=>{
    const url=$('.source a').href
    try{
      const res=await fetch(url)
      if(!res.ok)throw Error('Missing guide')
      await navigator.clipboard.writeText(await res.text())
      guide.textContent='Copied Markdown'
    }catch{
      guide.textContent='Open Markdown to copy'
    }
    setTimeout(()=>guide.textContent='Copy for agent',2400)
  }
}
