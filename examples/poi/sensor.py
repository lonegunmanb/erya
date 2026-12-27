"""One structured reading -> one neutral row. Unknown codes stay outside the graph."""
import argparse,csv
from pathlib import Path
MAP={'position':'at','control':'controls','session':'uses','communication':'contacts','dispatch':'sends',
     'delivery':'receives','read':'accesses','write':'affects','component':'part_of','dependency':'depends_on',
     'assignment':'assigned_to','status':'state','membership':'member_of','reference':'related'}
def convert(input_path,output_path):
    with input_path.open(encoding='utf-8-sig',newline='') as f: rows=list(csv.DictReader(f))
    unmapped=[]
    with output_path.open('x',encoding='utf8',newline='') as f:
        w=csv.writer(f,lineterminator='\n')
        w.writerow('id known at end source op x r y ref'.split())
        for d in sorted(rows,key=lambda a:int(a['received'])):
            r=MAP.get(d['code'])
            if not r or not d['subject'] or not d['object']:
                unmapped.append(d['id']); continue
            w.writerow([d['id'],d['received'],d['observed'],d['through'],d['family'],'edge',
                        'n:'+d['subject'],r,'n:'+d['object'],''])
    print('rows',len(rows),'unmapped',unmapped)
if __name__=='__main__':
    p=argparse.ArgumentParser()
    p.add_argument('input',type=Path); p.add_argument('output',type=Path)
    a=p.parse_args(); convert(a.input,a.output)
