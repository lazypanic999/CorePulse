#!/usr/bin/env python3
"""Use direct gNB pod DNS for the isolated lab's UERANSIM radio-link simulation."""
import argparse
import json
from pathlib import Path
import re
import subprocess

from corepulse_ownership import hold

NAME = 'corepulse-gnb-rls'


def replace_peer(config):
    old = re.compile(r'(?m)^([ \t]*-[ \t]*)gnb-service[ \t]*$')
    new = re.compile(r'(?m)^[ \t]*-[ \t]*corepulse-gnb-rls[ \t]*$')
    if 'gnbSearchList:' not in config or (len(old.findall(config)), len(new.findall(config))) not in ((1,0),(0,1)):
        raise ValueError('unexpected UE gNB search list')
    return old.sub(lambda m:m[1]+NAME, config)


def main():
    parser=argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--apply',action='store_true')
    args=parser.parse_args()
    if not args.apply:
        print('Plan: add an owned headless UDP/4997 service and point UE gnbSearchList at it. Restart UE/gNB through recover-service.sh afterward.')
        return
    hold('configure-rls-headless')
    context=subprocess.check_output(['kubectl','config','current-context'],text=True).strip()
    if context!='open5gs-lab':
        raise SystemExit('Requires open5gs-lab context')
    def get(resource):
        return json.loads(subprocess.check_output(['kubectl','--context','open5gs-lab','get',resource,'-n','open5gs','-o','json']))
    deployment=get('deployment/ueransim-ue')
    if deployment['spec']['template']['spec']['containers'][0]['image']!='towards5gs/ueransim-ue:v3.2.6':
        raise SystemExit('Unsupported UE image; inspect before patching')
    source=get('service/gnb-service')
    if source['spec']['selector']!={'app':'ueransim','component':'gnb'}:
        raise SystemExit('Unexpected gNB service selector')
    cm=get('configmap/ue-configmap')
    replacement=replace_peer(cm['data']['ue-config.yaml'])
    for svc in get('services')['items']:
        if svc['metadata']['name']==NAME and svc['metadata'].get('labels',{}).get('app.kubernetes.io/managed-by')!='corepulse':
            raise SystemExit('Refusing to replace an unmanaged service')
    service={'apiVersion':'v1','kind':'Service','metadata':{'name':NAME,'namespace':'open5gs','labels':{'app.kubernetes.io/managed-by':'corepulse'}},
             'spec':{'clusterIP':'None','selector':source['spec']['selector'],'ports':[{'name':'rls','port':4997,'targetPort':4997,'protocol':'UDP'}]}}
    subprocess.run(['kubectl','--context','open5gs-lab','apply','-f','-'],input=json.dumps(service),text=True,check=True)
    if replacement!=cm['data']['ue-config.yaml']:
        backup=Path('reports/ue-before-direct-rls.json')
        backup.parent.mkdir(exist_ok=True)
        if not backup.exists():
            backup.write_text(json.dumps(cm,indent=2)+'\n')
        subprocess.run(['kubectl','--context','open5gs-lab','patch','configmap/ue-configmap','-n','open5gs','--type=merge','-p',
                        json.dumps({'data':{'ue-config.yaml':replacement}})],check=True)
    print('Headless RLS peer configured. Use the owned service reset to reload it; no radio-link reliability claim is implied.')


if __name__=='__main__':
    main()
