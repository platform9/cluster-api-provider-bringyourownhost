#!/bin/bash

echo "after pf9-byohost-agent installation"
mkdir -p /var/log/pf9/byoh
mkdir -p /root/.byoh/

touch  /var/log/pf9/byoh/byoh-agent.log
if [ -f /binary/pf9-byoh-hostagent ]; then
	    chmod +x /binary/pf9-byoh-hostagent
	else
	    echo "Error: Binary file not found at /binary/pf9-byoh-hostagent"
	    exit 1
	fi

if [ ! -f /etc/systemd/system/pf9-byohost-agent.service ]; then
	    echo "Error: Service file not found at /etc/systemd/system/pf9-byohost-agent.service"
	    exit 1
	fi

mkdir -p /etc/pf9-byohost-agent.service.d/
touch /etc/pf9-byohost-agent.service.d/pf9-byohost-agent.conf
# --bootstrap-kubeconfig onboarding writes this file directly; fall back to the legacy scrape otherwise.
export NAMESPACE=$(cat /root/.byoh/namespace 2>/dev/null)
if [ -z "$NAMESPACE" ]; then
	export NAMESPACE=$(grep 'namespace: *' /root/.byoh/config | awk '{print $2}')
fi
export REGION=$(cat /root/.byoh/region)

echo "NAMESPACE=$NAMESPACE" > /etc/pf9-byohost-agent.service.d/pf9-byohost-agent.conf
echo "BOOTSTRAP_KUBECONFIG=/etc/pf9-byohost-agent.service.d/bootstrap-kubeconfig.yaml" >> /etc/pf9-byohost-agent.service.d/pf9-byohost-agent.conf 
echo "REGION=$REGION" >> /etc/pf9-byohost-agent.service.d/pf9-byohost-agent.conf 

systemctl daemon-reload
systemctl enable pf9-byohost-agent.service
# Starts it on install, restarts it onto the new binary on upgrade. --no-block
# so the install doesn't wait on the agent, which may be the process running it.
systemctl restart --no-block pf9-byohost-agent.service
