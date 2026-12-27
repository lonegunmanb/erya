"""POI-agnostic experiment v1. All clocks use integer minutes."""
from pathlib import Path
ROOT=Path(__file__).resolve().parent
TYPES={'n':'node','e':'sample','s':'string'}
KINDS='person group artifact place record system value unknown'.split()
ROLES='at controls uses contacts sends receives accesses affects part_of depends_on assigned_to state member_of related'.split()
RAW={'kind':'ns','functional':'s','different':'nn','edge':'ensn','forbidden':'ensn','expected':'ensn','coverage':'es'}
FEATURE={'small_in':'ns','live':'e','overlap':'ee','stable':'nsn','unseen':'e','high_in':'ns','high_out':'ns',
         'missing':'ensn','elapsed':'ee','unfilled':'ee','bond':'nsn'}
OUT={'distinct_node':'nn','current':'ensn','clash':'nsee','violation':'nsee','deviation':'nse',
     'influx':'nse','spread':'nse','gap':'nse','unmet':'nse','shared':'nnsnee','hint':'nnssnneeee','lead':'nsse','candidate':'nssesse','bridge':'nnsssesse'}
SIG={**RAW,**FEATURE,**OUT}
W=60
H=4
GRACE=5
RULES=(ROOT/'rules.mg').read_text(encoding='utf8').splitlines()
AUTHOR={'kind':'USER','identity_id':'user:admin'}
SPACE='/lab'
def ontology():
    terms=[]; rules=[]
    common=dict(origin_space=SPACE,version=1,lifecycle='ACTIVE')
    for k in TYPES.values():
        if k!='string': terms.append(dict(name=k,kind='ENTITY_KIND',**common))
    for n,s in SIG.items():
        terms.append(dict(name=n,kind='PREDICATE',roles=[dict(name='arg'+str(i),entity_kind=TYPES[a]) for i,a in enumerate(s)],**common))
    for i,r in enumerate(RULES,1):
        h=r.split('(')[0]
        rules.append(dict(id='poi%02d'%i,head_predicate=h,head_arity=len(SIG[h]),mangle_clause=r,**common))
    return dict(terms=terms,rules=rules)
