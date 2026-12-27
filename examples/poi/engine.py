"""Reference interpreter for the positive, nonrecursive, ordered subset in rules.mg."""
import re, csv
from collections import defaultdict
from itertools import combinations
from schema import *

def parse(line):
    head,body=line[:-1].split(' :- ')
    def atom(a):
        name,vs=a[:-1].split('(')
        vs=vs.split(',')
        assert len(vs)==len(SIG[name]),a
        return name,vs
    h=atom(head); terms=[]; constraints=[]; types={}
    for x in body.split(', '):
        if ' != ' in x:
            constraints.append(x.split(' != ')); continue
        a=atom(x); terms.append(a)
        for v,k in zip(a[1],SIG[a[0]]):
            assert types.setdefault(v,k)==k,(line,v)
    for v,k in zip(h[1],SIG[h[0]]):
        assert (k=='s' if v.startswith('"') else types[v]==k),line
    assert all(v in types for pair in constraints for v in pair)
    return h,terms,constraints
PROGRAM=list(map(parse,RULES))

def evaluate(facts):
    proofs={k:set(v) for k,v in facts.items()}
    db=defaultdict(set)
    for name,args in facts: db[name].add(args)
    for (head,vs),body,neq in PROGRAM:
        rows=[{}]
        for name,cols in body:
            if not rows: break
            joins=[(i,c) for i,c in enumerate(cols) if c in rows[0]]
            idx=defaultdict(list)
            for a in db[name]: idx[tuple(a[i] for i,_ in joins)].append(a)
            rows=[dict(d,**dict(zip(cols,a))) for d in rows for a in idx[tuple(d[c] for _,c in joins)]]
        for d in rows:
            if all(d[a]!=d[b] for a,b in neq):
                val=tuple(v[1:-1] if v.startswith('"') else d[v] for v in vs)
                db[head].add(val)
                refs=set.union(*(proofs[name,tuple(d[c] for c in cols)] for name,cols in body))
                proofs.setdefault((head,val),set()).update(refs)
    return db,proofs

def read(path):
    with open(path,encoding='utf-8-sig',newline='') as f:
        rd=csv.DictReader(f)
        if rd.fieldnames!='id known at end source op x r y ref'.split(): raise ValueError('CSV header')
        rows=list(rd)
    if not rows: raise ValueError('empty input')
    seen={}; last=-1
    for d in rows:
        i=d['id']; op=d['op']; ref=d['ref']
        def check(ok):
            if not ok: raise ValueError('invalid or unsupported row '+str(d))
        check(None not in d and None not in d.values() and i not in seen and re.fullmatch('[A-Za-z0-9_-]+',i) and d['source'])
        k=int(d['known']); a=int(d['at'] or k); b=int(d['end'] or a)
        check(k>=last and 0<=a<=b and (a<=k or op=='expected'))
        if op=='coverage': check(b<=k)
        if op=='edge': check(b<=k) # never disclose future end times of observations
        last=k; d.update(k=k,a=a,b=b)
        x,r,y=d['x'],d['r'],d['y']; e='e:'+i
        if op in RAW:
            check(not ref)
            if op=='kind':
                check(y in KINDS and not r); args=(x,y)
            elif op=='different':
                check(x!=y and not r); args=(x,y)
            else:
                check(r in ROLES)
                if op in ('functional','coverage'):
                    check(not x and not y); args=(r,) if op=='functional' else (e,r)
                else: args=(e,x,r,y)
            for v,t in zip(args,SIG[op]):
                if t=='n': check(re.fullmatch('n:[A-Za-z0-9_-]+',v))
            d['fact']=(op,args)
        else:
            check(not x and not y and not r)
            if op=='tick': check(not ref)
            else:
                check(ref in seen and seen[ref]['k']<k)
                if op=='withdraw': check(seen[ref]['op'] not in ('withdraw','tick'))
                else:
                    check(op in ('copy','refute','confirm') and seen[ref]['op'] in RAW)
                    d['fact']=seen[ref]['fact']
        seen[i]=d
    return rows

def compile_step(batch,seen_nodes,seq):
    m=defaultdict(list)
    for d in batch:
        i=d['id']; op=d['op']
        if op=='tick': continue
        if op=='withdraw':
            m['tombstones'].append(dict(id='t-'+i,target_kind='OBSERVATION',target_id=d['ref'],reason='withdraw '+i,seq=seq,author=AUTHOR))
            continue
        name,args=d['fact']
        obs=dict(id=i,space_path=SPACE,source_id=d['source'],source_kind='DIRECT_RECORD',seq=seq,author=AUTHOR,
                 excerpt=' '.join([op,*args,str(d['a']),str(d['b'])]))
        if op=='copy': obs.update(source_kind='HEARSAY_REPOST',cites_obs_ids=[d['ref']])
        m['observations'].append(obs)
        for v,t in zip(args,SIG[name]):
            if t!='s' and v not in seen_nodes:
                m['mentions'].append(dict(id=v,obs_id=i,entity_kind=TYPES[t],surface_text=v,seq=seq))
                seen_nodes.add(v)
        m['claims'].append(dict(id='c-'+i,obs_id=i,predicate=name,arg_mention_ids=args,
                                polarity='NEGATIVE' if op=='refute' else 'POSITIVE',seq=seq,author=AUTHOR))
    return dict(m)

def adjudicate(rows):
    dead={d['ref'] for d in rows if d['op']=='withdraw'}
    pos=defaultdict(set); neg=set()
    for d in rows:
        if 'fact' not in d or d['id'] in dead: continue
        if d['op']=='refute': neg.add(d['fact'])
        elif d['op']=='copy':
            if d['ref'] not in dead: pos[d['fact']].add(d['ref'])
        else: pos[d['fact']].add(d['id'])
    return {k:v for k,v in pos.items() if k not in neg},set(pos)&neg

def features(t,rows,base,disputes):
    # No labels, node kinds or role literals are read here.
    byid={'e:'+d['id']:d for d in rows}
    groups=defaultdict(list); out=defaultdict(set)
    for (n,a),roots in base.items(): groups[n].append((a,roots))
    def add(name,args,*sets):
        out[name,args].update(set.union(*sets))
    def spans(e,l,h):
        d=byid[e]; return d['a']<=h and d['b']>=l
    def covers(r,l,h):
        return [(c,z) for (c,s),z in groups['coverage'] if r==s and byid[c]['a']<=l and byid[c]['b']>=h]
    def blocked(r,l,h):
        return any(n=='edge' and a[2]==r and spans(a[0],l,h) for n,a in disputes)
    lo=t-W+1
    bins=[defaultdict(set) for _ in range(H+1)]
    live=[]; slots=defaultdict(list)
    for (e,x,r,y),z in groups['edge']:
        for j in range(H+1):
            if spans(e,lo-j*W,t-j*W): bins[j][x,r,y].update(z)
        if spans(e,lo,t):
            add('live',(e,),z); live.append((e,x,r,y,z)); slots[x,r].append((e,z))
    for (f,x,r,y),z in groups['forbidden']:
        for e,u in slots[x,r]:
            if spans(f,max(lo,byid[e]['a']),min(t,byid[e]['b'])): add('overlap',(e,f),z,u)
    for values in slots.values():
        for (e,z),(f,u) in combinations(values,2):
            if spans(f,max(lo,byid[e]['a']),min(t,byid[e]['b'])):
                add('overlap',(e,f),z,u); add('overlap',(f,e),z,u)
    hist=bins[1:]; now=bins[0]
    incoming=defaultdict(list)
    for (x,r,y),z in now.items(): incoming[y,r].append(z)
    for (y,r),zs in incoming.items():
        if 2<=len(zs)<=3: add('small_in',(y,r),*zs)
    for r in {r for b in bins for x,r,y in b}:
        cert=covers(r,lo-H*W,lo-1)
        if not cert or blocked(r,lo-H*W,lo-1): continue
        proof=set.union(*(z for _,z in cert))
        sets=[{(x,y) for x,s,y in b if s==r} for b in hist]
        old=set.union(*sets)
        for x,y in set.intersection(*sets):
            zz=proof.union(*(b[x,r,y] for b in hist))
            add('stable',(x,r,y),zz)
            if x!=y and sum(a==x or b==y for a,b in old)==1:
                add('bond',(x,r,y),zz)
            if (x,r,y) not in now and not blocked(r,lo,t):
                for c,z in covers(r,lo,t): add('missing',(c,x,r,y),z)
        for e,x,s,y,z in live:
            if s==r and (x,y) not in old: add('unseen',(e,),z,proof)
        for axis,p in [(0,'high_out'),(1,'high_in')]:
            for v in {(x,y)[axis] for x,s,y in now if s==r}:
                mx=max(sum(pair[axis]==v for pair in b) for b in sets)
                matched=[z for (x,s,y),z in now.items() if r==s and (x,y)[axis]==v]
                if len(matched)>=max(3,mx+2,2*mx):
                    prior=[z for b in hist for (x,s,y),z in b.items() if s==r and (x,y)[axis]==v]
                    add(p,(v,r),proof,*matched,*prior)
    for (f,x,r,y),z in groups['expected']:
        a=byid[f]['a']; b=byid[f]['b']+GRACE
        if not lo<=b<=t or blocked(r,a,b): continue
        for c,u in covers(r,a,b):
            add('elapsed',(c,f),u,z)
            if not any((x,r,y)==(xx,s,yy) and spans(e,a,b) for (e,xx,s,yy),_ in groups['edge']):
                add('unfilled',(c,f),u,z)
    return out

def route(db,base,rows,proofs):
    # Require different independent source groups on two focal samples.
    src={d['id']:d['source'] for d in rows}
    roots={a[0]:z for (p,a),z in base.items() if p in ('coverage','edge')}
    kinds=defaultdict(set)
    for x,k in db['kind']: kinds[x].add(k)
    accepted={}; rejected=set()
    for pred in ('candidate','bridge'):
        for row in sorted(db[pred]):
            x,*_,a,r,e,b,s,f=row
            pair=(x,) if pred=='candidate' else tuple(sorted(row[:2]))
            if pred=='candidate' and (a,r,e)>(b,s,f): continue
            g={src[i] for i in roots[e]}; h={src[i] for i in roots[f]}
            if not (g and h and g.isdisjoint(h)) or 'unknown' in g|h:
                rejected.add(pair); continue
            accepted.setdefault(pair,dict(path=pred,args=row,anchors=pair,
                people=[u for u in pair if kinds[u]=={'person'}],
                support=sorted(proofs[pred,row]),focal_roots=[sorted(roots[e]),sorted(roots[f])],groups=[sorted(g),sorted(h)]))
    return accepted,sorted(rejected-set(accepted))

def replay(rows):
    from itertools import groupby
    seen=set(); prefix=[]; previous=set(); prevleads=set(); steps=[]; trace=[]
    for seq,(t,g) in enumerate(groupby(rows,key=lambda d:d['k']),1):
        batch=list(g); prefix.extend(batch)
        base,disputes=adjudicate(prefix)
        feat=features(t,prefix,base,disputes)
        db,proofs=evaluate({**base,**feat})
        picks,held=route(db,base,prefix,proofs)
        keys=set(picks)
        leads={(x,a,r) for x,a,r,e in db['lead']}
        hints=sorted({tuple(sorted(a[:2])) for a in db['hint']})
        trace.append(dict(known=t,hints=hints,opened=sorted(leads-prevleads),closed=sorted(prevleads-leads),
            leads=sorted(db['lead']),lead_support=[dict(args=v,roots=sorted(proofs['lead',v])) for v in sorted(db['lead'])],held=held,wake=[picks[k] for k in sorted(keys-previous)],
            active=[picks[k] for k in sorted(keys)],cleared=sorted(previous-keys),contested=sorted(disputes),
            reasons={p:sorted(db[p]) for p in OUT if db[p] and p not in ('shared','current','distinct_node','lead','candidate','bridge')}))
        steps.append(dict(seq=seq,known=t,mutation=compile_step(batch,seen,seq),
            baseline=[dict(predicate=n,args=a,root_obs_ids=sorted(z),origin_space=SPACE) for (n,a),z in sorted(feat.items())],
            expected=[dict(predicate=n,args=a) for n in sorted(OUT) for a in sorted(db[n])],
            safe_raw=[dict(predicate=n,args=a,root_obs_ids=sorted(z)) for (n,a),z in sorted(base.items())]))
        previous=keys; prevleads=leads
    return trace,dict(ontology=ontology(),derived=sorted(OUT),raw=sorted(RAW),steps=steps)
