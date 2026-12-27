"""Offline scoring on sealed JSONL. Inputs must be exhaustively labelled per evaluated case."""
from pathlib import Path
import argparse,csv,json
def grade(gold,out,mode):
    with open(gold,encoding='utf-8-sig',newline='') as f: rows=list(csv.DictReader(f))
    if not rows: raise ValueError('no labels')
    report=[]
    for case in sorted({d['case'] for d in rows}):
        if Path(case).name!=case: raise ValueError(case)
        g=[d for d in rows if d['case']==case]
        trace=[json.loads(s) for s in (out/(case+'.'+mode+'.jsonl')).read_text(encoding='utf8').splitlines()]
        wakes=[(s['known'],w) for s in trace for w in s['wake']]
        calls=[(t,x) for t,w in wakes for x in w['people']]
        leads=[(s['known'],x) for s in trace for x in set([v[0] for v in s['opened']]+[x for pair in s['hints'] for x in pair])]
        used=set(); detail=[]
        for d in g:
            kind=d['kind']; x=d['target']
            if kind=='none':
                if len(g)!=1: raise ValueError('none cannot be mixed')
                continue
            if kind not in ('person','clue'): raise ValueError(kind)
            a,b=int(d['earliest']),int(d['deadline'])
            if a>b or sum(z['target']==x and z['kind']==kind for z in g)!=1: raise ValueError(d)
            stream=calls if kind=='person' else leads
            hits=[(i,t) for i,(t,y) in enumerate(stream) if y==x and a<=t<=b]
            t=hits[0][1] if hits else None
            if hits and kind=='person': used.add(hits[0][0])
            detail.append(dict(target=x,kind=kind,first=t,lead_minutes=None if t is None else b-t))
        report.append(dict(case=case,wake_calls=len(wakes),person_alerts=len(calls),matched_person_alerts=len(used),
            unmatched_person_alerts=[v for i,v in enumerate(calls) if i not in used],targets=detail))
    return report
if __name__=='__main__':
    p=argparse.ArgumentParser()
    p.add_argument('gold',type=Path)
    p.add_argument('--out',type=Path,default=Path('out'))
    p.add_argument('--checked',action='store_true')
    a=p.parse_args()
    print(json.dumps(grade(a.gold,a.out,'checked' if a.checked else 'reference'),ensure_ascii=False,indent=2))
