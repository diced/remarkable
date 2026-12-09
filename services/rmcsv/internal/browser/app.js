"use strict";

const el=id=>document.getElementById(id);
let session=sessionStorage.getItem("reader-session") || "";
let docs=[], byID=new Map(), inTrash=false, folder="";
let generation=0;

function message(text){el("message").textContent=text;}
function gate(){
  generation++;
  docs=[];byID.clear();folder="";inTrash=false;el("search").value="";el("rows").replaceChildren();
  session="";sessionStorage.removeItem("reader-session");
  el("gate").hidden=false;el("workspace").hidden=true;el("lock").hidden=true;
}
async function post(route,data={}){
  const headers={"Content-Type":"application/json"};
  if(session)headers.Authorization="Bearer "+session;
  const response=await fetch(route,{method:"POST",headers,body:JSON.stringify(data),credentials:"omit",referrerPolicy:"no-referrer",cache:"no-store"});
  if(!response.ok){
    if(response.status===401 && route!=="/api/unlock")gate();
    throw Error((await response.text()).trim() || "Request failed");
  }
  return response;
}
async function refresh(){
  const id=++generation;
  message("Reading library…");
  const data=await (await post("/api/catalog")).json();
  if(id!==generation)return;
  docs=data;
  byID=new Map(docs.map(d=>[d.id,d]));
  el("gate").hidden=true;el("workspace").hidden=false;el("lock").hidden=false;
  draw();message("");
}
function view(trash,parent=""){
  inTrash=trash;folder=parent;el("search").value="";draw();
}
function draw(){
  const current=byID.get(folder);
  if(folder&&!current)folder="";
  const query=el("search").value.trim().toLocaleLowerCase();
  const tab=inTrash?"Trash":"My files";
  el("library").setAttribute("aria-pressed",String(!inTrash));
  el("trash").setAttribute("aria-pressed",String(inTrash));
  el("back").hidden=!folder;
  el("title").textContent=current?current.title:tab;
  const visible=docs.filter(d=>{
    if(d.trash!==inTrash)return false;
    if(query)return (d.title+" "+d.folder).toLocaleLowerCase().includes(query);
    if(folder)return d.parent===folder;
    const parent=byID.get(d.parent);
    return !parent||parent.trash!==inTrash||parent.kind!=="folder";
  }).sort((a,b)=>Number(b.kind==="folder")-Number(a.kind==="folder")||a.title.localeCompare(b.title));
  const fragment=document.createDocumentFragment();
  for(const d of visible){
    const row=document.createElement("li"), info=document.createElement("div"), actions=document.createElement("div");
    info.className="details";actions.className="actions";
    const title=document.createElement("strong"), sub=document.createElement("small");
    title.textContent=d.title;sub.textContent=d.kind+(query&&d.folder?" · "+d.folder:"");
    info.append(title,sub);
    function action(label,fn){
      const btn=document.createElement("button");
      btn.textContent=label;
      btn.onclick=async()=>{btn.disabled=true;try{await fn();}catch(e){message(e.message);}finally{btn.disabled=false;}};
      actions.append(btn);
    }
    if(d.kind==="folder")action("Open folder",()=>view(inTrash,d.id));
    else{
      action("Export .rmdoc",()=>download(d,false));
      if(d.kind==="pdf")action("Original PDF",()=>download(d,true));
    }
    row.append(info,actions);fragment.append(row);
  }
  el("rows").replaceChildren(fragment);
  el("empty").hidden=visible.length!==0;
  el("empty").textContent=query?"No matching titles or folders.":"This view is empty.";
}
async function download(d,pdf){
  message("Verifying download…");
  const res=await post(pdf?"/api/pdf":"/api/export",{id:d.id});
  const blob=await res.blob();
  const url=URL.createObjectURL(blob),link=document.createElement("a");
  const name=d.title.replace(/[^\p{L}\p{N}\s_()-]/gu,"_").trim().slice(0,100)||"notebook";
  link.href=url;link.download=name+(pdf?".pdf":".rmdoc");
  document.body.append(link);link.click();link.remove();
  setTimeout(()=>URL.revokeObjectURL(url),30000);
  message("Download ready.");
}
el("keyfile").onchange=async e=>{
  const f=e.target.files[0];e.target.value="";if(!f)return;
  try{
    if(f.size>128)throw Error("Choose the unlock file printed by the reader.");
    const {session:token}=await (await post("/api/unlock",{code:(await f.text()).trim()})).json();
    session=token;sessionStorage.setItem("reader-session",session);
    await refresh();
  }catch(err){message(err.message);}
};
el("lock").onclick=async()=>{try{await post("/api/lock");gate();message("Locked. Choose the unlock file again to reopen.");}catch(e){message(e.message);}};
el("library").onclick=()=>view(false);el("trash").onclick=()=>view(true);
el("back").onclick=()=>{const f=byID.get(folder),p=byID.get(f?.parent);view(inTrash,p?.trash===inTrash?p.id:"");};
el("search").oninput=draw;
el("refresh").onclick=()=>refresh().catch(e=>message(e.message));
if(session)refresh().catch(e=>message(e.message));
