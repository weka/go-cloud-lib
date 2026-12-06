package clusterize

import (
	"fmt"
	"strings"

	"github.com/weka/go-cloud-lib/functions_def"

	"github.com/lithammer/dedent"
)

type DataProtectionParams struct {
	StripeWidth     int
	ProtectionLevel int
	Hotspare        int
}

type ClusterParams struct {
	VMNames                   []string
	IPs                       []string
	ClusterName               string
	Prefix                    string
	ClusterizationTarget      int
	SetObs                    bool
	CreateConfigFs            bool
	ObsScript                 string
	TieringSSDPercent         int
	TieringTargetSSDRetention int
	TieringStartDemote        int
	DataProtection            DataProtectionParams
	InstallDpdk               bool
	AddFrontend               bool
	FindDrivesScript          string
	ProxyUrl                  string
	WekaHomeUrl               string
	PreStartIoScript          string
	PostClusterCreationScript string
	SetDefaultFs              bool
	PostClusterSetupScript    string
}

type ClusterizeScriptGenerator struct {
	Params  ClusterParams
	FuncDef functions_def.FunctionDef
}

func (c *ClusterizeScriptGenerator) GetClusterizeScript() string {
	reportFuncDef := c.FuncDef.GetFunctionCmdDefinition(functions_def.Report)
	clusterizeFinFuncDef := c.FuncDef.GetFunctionCmdDefinition(functions_def.ClusterizeFinalization)
	fetchFuncDef := c.FuncDef.GetFunctionCmdDefinition(functions_def.Fetch)
	params := c.Params

	clusterizeScriptTemplate := `
	#!/bin/bash
	set -ex
	VMS=(%s)
	IPS=(%s)
	CLUSTER_NAME=%s
	HOSTS_NUM=%d
	SET_OBS=%t
	STRIPE_WIDTH=%d
	PROTECTION_LEVEL=%d
	HOTSPARE=%d
	INSTALL_DPDK=%t
	ADD_FRONTEND=%t
	PROXY_URL="%s"
	WEKA_HOME_URL="%s"
	TARGET_SSD_RETENTION=%d
	START_DEMOTE=%d
	SET_DEFAULT_FS=%t

	mkdir -p /opt/weka/tmp
	cat >/opt/weka/tmp/find_drives.py <<EOL%sEOL

	# fetch function definition
	%s

	set +x
	fetch_result=$(fetch "{\"fetch_weka_credentials\": true, \"show_admin_password\": true}")
	if [ -z "$fetch_result" ] || [ "$fetch_result" == "null" ]; then
		report "{\"hostname\": \"$HOSTNAME\", \"type\": \"error\", \"message\": \"Failed fetching weka credentials\"}"
		exit 1
	fi
	export WEKA_DEPLOYMENT_USERNAME="$(echo $fetch_result | jq -r .username)"
	if [ -z "$WEKA_DEPLOYMENT_USERNAME" ] || [ "$WEKA_DEPLOYMENT_USERNAME" == "null" ]; then
		report "{\"hostname\": \"$HOSTNAME\", \"type\": \"error\", \"message\": \"Failed fetching deployment username\"}"
		exit 1
	fi
	export WEKA_DEPLOYMENT_PASSWORD="$(echo $fetch_result | jq -r .password)"
	if [ -z "$WEKA_DEPLOYMENT_PASSWORD" ] || [ "$WEKA_DEPLOYMENT_PASSWORD" == "null" ]; then
		report "{\"hostname\": \"$HOSTNAME\", \"type\": \"error\", \"message\": \"Failed fetching deployment password\"}"
		exit 1
	fi
	export WEKA_ADMIN_PASSWORD="$(echo $fetch_result | jq -r .admin_password)"
	if [ -z "$WEKA_ADMIN_PASSWORD" ] || [ "$WEKA_ADMIN_PASSWORD" == "null" ]; then
		report "{\"hostname\": \"$HOSTNAME\", \"type\": \"error\", \"message\": \"Failed fetching admin password\"}"
		exit 1
	fi
	export WEKA_RUN_CREDS="-e WEKA_USERNAME=admin -e WEKA_PASSWORD=$WEKA_ADMIN_PASSWORD"
	devices=$(weka local run --container compute0 $WEKA_RUN_CREDS bash -ce 'wapi machine-query-info --info-types=DISKS -J | python3 /opt/weka/tmp/find_drives.py')
	set -x
	devices=($devices)

	CONTAINER_NAMES=(drives0 compute0)
	PORTS=(14000 15000)

	# report function definition
	%s

	# clusterize_finalization function definition
	%s

	last_vm_name=${VMS[${#VMS[@]} - 1]}
	report "{\"hostname\": \"$HOSTNAME\", \"type\": \"progress\", \"message\": \"This ($last_vm_name) is instance $HOSTS_NUM that is ready for clusterization\"}"

	if [[ $ADD_FRONTEND == true ]]; then
		CONTAINER_NAMES+=(frontend0)
		PORTS+=(16000)
	fi


	HOST_IPS=()
	HOST_NAMES=()
	for i in "${!IPS[@]}"; do
		host=${IPS[i]}
		[[ $host == *:* ]] && host="[$host]"
		for j in "${!PORTS[@]}"; do
			HOST_IPS+=("$host:${PORTS[j]}")
			HOST_NAMES+=($(echo "${VMS[i]}-${CONTAINER_NAMES[j]}"))
		done
	done
	host_ips=$(IFS=, ;echo "${HOST_IPS[*]}")
	host_names=$(IFS=' ' ;echo "${HOST_NAMES[*]}")

	report "{\"hostname\": \"$HOSTNAME\", \"type\": \"progress\", \"message\": \"Running Clusterization\"}"

	vms_string=$(printf "%%s "  "${VMS[@]}" | rev | cut -c2- | rev)

	# the raft council must keep quorum after losing PROTECTION_LEVEL leaders, i.e. have 2 * PROTECTION_LEVEL + 1 members;
	# weka cluster create defaults to 5, which is only correct for PROTECTION_LEVEL=2
	RAFT_SIZE=$((2 * PROTECTION_LEVEL + 1))

	set +x
	weka cluster create $host_names --host-ips $host_ips --admin-password "$WEKA_ADMIN_PASSWORD" --leadership-size "$RAFT_SIZE" || (report "{\"hostname\": \"$HOSTNAME\", \"type\": \"error\", \"message\": \"Failed creating cluster\"}" && exit 1)
	weka user login admin $WEKA_ADMIN_PASSWORD

	# setup weka deployment user (internal, only used by cloud functions)
	# weka user add <username> <role> [password]
	weka user add $WEKA_DEPLOYMENT_USERNAME clusteradmin "$WEKA_DEPLOYMENT_PASSWORD" || report "{\"hostname\": \"$HOSTNAME\", \"type\": \"error\", \"message\": \"Failed creating deployment user\"}"
	weka user
	set -x
	
	report "{\"hostname\": \"$HOSTNAME\", \"type\": \"progress\", \"message\": \"Deployment user was created successfully\"}"
	# post cluster creation script
	function post_cluster_creation() {
		echo "running post cluster creation script"
		%s
	}
	post_cluster_creation || report "{\"hostname\": \"$HOSTNAME\", \"type\": \"error\", \"message\": \"Failed running post cluster create script\"}"
	
	sleep 30s

	report "{\"hostname\": \"$HOSTNAME\", \"type\": \"progress\", \"message\": \"Adding drives\"}"

	DRIVE_NUMS=( $(weka cluster container -o id,container --no-header | awk '$2 ~ /drives/ {print $1}') )
	devices_str=$(IFS=' ' ;echo "${devices[*]}")

	function add_drives() {
		bad_drives=false
		drive_num=$1
		drive_container_info=$(weka cluster container $drive_num -J)
		drive_container_hostname=$(echo $drive_container_info | jq -r '.[0].hostname')
		if ! output=$(weka cluster drive add $drive_num $devices_str 2>&1); then
			output="${output//$'\n'/ }"
			report "{\"hostname\": \"$drive_container_hostname\", \"type\": \"error\", \"message\": \"Failed adding drives for drive container $drive_num: $devices_str Error: $output\"}"
		else
			report "{\"hostname\": \"$HOSTNAME\", \"type\": \"progress\", \"message\": \"Drives added successfully for $drive_container_hostname\"}"
		fi
	}

	for drive_container_id in "${DRIVE_NUMS[@]}"; do
		add_drives $drive_container_id &
		sleep 0.1 # give some time between drives additions to allow first drives additions to complete
	done
	wait

	weka cluster update --cluster-name="$CLUSTER_NAME"

	if [ -n "$PROXY_URL" ]; then
		weka cloud proxy --set "$PROXY_URL"
	fi
	cloud_url_option=""
	if [ -n "$WEKA_HOME_URL" ]; then
		cloud_url_option="--cloud-url $WEKA_HOME_URL"
	fi
	weka cloud enable $cloud_url_option || true # skipping required for private network

	if [ "$STRIPE_WIDTH" -gt 0 ] && [ "$PROTECTION_LEVEL" -gt 0 ]; then
		weka cluster update --data-drives $STRIPE_WIDTH --parity-drives $PROTECTION_LEVEL
	fi

	if [ "$RAFT_SIZE" -gt 5 ]; then
		weka cluster update --bucket-raft-size "$RAFT_SIZE" || (report "{\"hostname\": \"$HOSTNAME\", \"type\": \"error\", \"message\": \"Failed updating raft size to $RAFT_SIZE\"}" && exit 1)
	fi

	weka cluster hot-spare $HOTSPARE

	# pre start-io script
	function pre_start_io() {
		echo "running pre start-io script"
		%s
	}
	pre_start_io || report "{\"hostname\": \"$HOSTNAME\", \"type\": \"error\", \"message\": \"Failed running pre start-io script\"}"

	report "{\"hostname\": \"$HOSTNAME\", \"type\": \"progress\", \"message\": \"Running start-io\"}"
	weka cluster start-io
	
	sleep 15s
	
	weka cluster process
	weka cluster drive
	weka cluster container
	
	weka fs group create default --target-ssd-retention=$TARGET_SSD_RETENTION --start-demote=$START_DEMOTE || report "{\"hostname\": \"$HOSTNAME\", \"type\": \"error\", \"message\": \"Failed to create fs group\"}"
	weka fs create .config_fs default 50GiB
	report "{\"hostname\": \"$HOSTNAME\", \"type\": \"progress\", \"message\": \"FS '.config_fs' was created successfully\"}"
	weka nfs global-config set --config-fs .config_fs || echo "Failed to set NFS global config fs"
	weka dataservice global-config set --config-fs .config_fs || true

	if [[ $SET_DEFAULT_FS == true ]]; then
		unprovisioned_bytes=""
		elapsed=0
		max_wait=600
		sleep_duration=10

		while [ $elapsed -lt $max_wait ]; do
			output=$(weka status -J 2>&1)
			if unprovisioned_bytes=$(echo "$output" | jq -r .capacity.unprovisioned_bytes 2>&1) && [ "$unprovisioned_bytes" != "null" ]; then
				break
			fi

			report "{\"hostname\": \"$HOSTNAME\", \"type\": \"progress\", \"message\": \"Failed to fetch capacity from weka, retrying in ${sleep_duration}s (elapsed: ${elapsed}s). Error: $unprovisioned_bytes\"}"
			sleep $sleep_duration
			elapsed=$((elapsed + sleep_duration))
			sleep_duration=$((sleep_duration * 2 > 120 ? 120 : sleep_duration * 2))
		done

		if [ -z "$unprovisioned_bytes" ] || [ "$unprovisioned_bytes" == "null" ]; then
			report "{\"hostname\": \"$HOSTNAME\", \"type\": \"error\", \"message\": \"Failed to fetch capacity after 10 minutes\"}"
			exit 1
		fi

		weka fs create default default "$unprovisioned_bytes"B
		report "{\"hostname\": \"$HOSTNAME\", \"type\": \"progress\", \"message\": \"Default FS was created successfully\"}"
	fi

	if [[ $INSTALL_DPDK == true ]]; then
		weka alerts mute NodeRDMANotActive 365d
	else
		weka alerts mute JumboConnectivity 365d
		weka alerts mute UdpModePerformanceWarning 365d
	fi

	echo "completed successfully" > /tmp/weka_clusterization_completion_validation
	report "{\"hostname\": \"$HOSTNAME\", \"type\": \"progress\", \"message\": \"Clusterization completed successfully\"}"

	clusterize_finalization "{}"

	if [[ $SET_OBS == true ]]; then
		function set_obs() {
			# 'set obs' script
			%s
		}
		set_obs || (report "{\"hostname\": \"$HOSTNAME\", \"type\": \"error\", \"message\": \"OBS setup failed\"}" && exit 1)
		OBS_TIERING_SSD_PERCENT=%d
		tiering_percent=$(($unprovisioned_bytes * 100 / $OBS_TIERING_SSD_PERCENT)) || (report "{\"hostname\": \"$HOSTNAME\", \"type\": \"error\", \"message\": \"Tiering percent calculation failed\"}" && exit 1)
		weka fs update default --total-capacity "$tiering_percent"B || (report "{\"hostname\": \"$HOSTNAME\", \"type\": \"error\", \"message\": \"Tiering update failed\"}" && exit 1)
		report "{\"hostname\": \"$HOSTNAME\", \"type\": \"progress\", \"message\": \"OBS setup completed successfully\"}"
	else
		report "{\"hostname\": \"$HOSTNAME\", \"type\": \"progress\", \"message\": \"Skipping OBS setup\"}"
	fi

	post_cluster_setup_script="%s"
	if [ -n "$post_cluster_setup_script" ]; then
		report "{\"hostname\": \"$HOSTNAME\", \"type\": \"progress\", \"message\": \"Running post cluster setup script\"}"
		post_cluster_setup_script_path=/tmp/weka_post_cluster_setup_script.sh
		echo "$post_cluster_setup_script" > "$post_cluster_setup_script_path"
		chmod +x "$post_cluster_setup_script_path"
		echo "running post clusterization script"
		if "$post_cluster_setup_script_path"; then
			report "{\"hostname\": \"$HOSTNAME\", \"type\": \"progress\", \"message\": \"Running post cluster setup script completed successfully\"}"
		else
			report "{\"hostname\": \"$HOSTNAME\", \"type\": \"error\", \"message\": \"Running post cluster setup script failed\"}"
		fi
	fi
	`
	script := fmt.Sprintf(
		dedent.Dedent(clusterizeScriptTemplate),
		strings.Join(params.VMNames, " "),
		strings.Join(params.IPs, " "),
		params.ClusterName,
		params.ClusterizationTarget,
		params.SetObs,
		params.DataProtection.StripeWidth,
		params.DataProtection.ProtectionLevel,
		params.DataProtection.Hotspare,
		params.InstallDpdk,
		params.AddFrontend,
		params.ProxyUrl,
		params.WekaHomeUrl,
		params.TieringTargetSSDRetention,
		params.TieringStartDemote,
		params.SetDefaultFs,
		params.FindDrivesScript,
		fetchFuncDef,
		reportFuncDef,
		clusterizeFinFuncDef,
		params.PostClusterCreationScript,
		params.PreStartIoScript,
		params.ObsScript,
		params.TieringSSDPercent,
		params.PostClusterSetupScript,
	)
	return script
}
