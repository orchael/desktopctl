package main

import (
	"fmt"

	"github.com/pulumi/pulumi-aws/sdk/v6/go/aws/cloudwatch"
	"github.com/pulumi/pulumi-aws/sdk/v6/go/aws/ec2"
	"github.com/pulumi/pulumi-aws/sdk/v6/go/aws/route53"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi/config"
)

const (
	defaultBridgePort = 9445
	novncHTTPSPort    = 8443
	defaultVolumeSize = 100
)

func main() {
	pulumi.Run(run)
}

func run(ctx *pulumi.Context) error {
	cfg := config.New(ctx, "")
	awsCfg := config.New(ctx, "aws")

	desktopID := cfg.Require("desktopId")
	desktopName := cfg.Get("desktopName")
	githubOwner := cfg.Require("githubOwner")
	zone := cfg.Get("zone")
	dnsEnabled := cfg.Get("dnsEnabled") != "false"
	if dnsEnabled && zone == "" {
		return fmt.Errorf("zone is required when DNS is enabled")
	}
	instanceType := cfg.Get("instanceType")
	if instanceType == "" {
		instanceType = "t3.large"
	}
	subnetID := cfg.Require("subnetId")
	sgID := cfg.Require("securityGroupId")
	var configuredPorts []int
	if err := cfg.GetObject("allowPorts", &configuredPorts); err != nil {
		return fmt.Errorf("read allowPorts: %w", err)
	}
	allowedPorts, err := validateDesktopAllowedPorts(configuredPorts)
	if err != nil {
		return err
	}
	instanceProfile := cfg.Require("instanceProfile")
	region := awsCfg.Require("region")
	sshKeyName := cfg.Get("sshKeyName")
	environment := cfg.Get("environment")
	if environment == "" {
		environment = "dev"
	}
	bridgePort := cfg.GetInt("bridgePort")
	if bridgePort == 0 {
		bridgePort = defaultBridgePort
	}
	volumeSize := cfg.GetInt("volumeSize")
	if volumeSize <= 0 {
		volumeSize = defaultVolumeSize
	}
	if volumeSize <= 0 {
		return fmt.Errorf("volumeSize must be a positive integer, got %d", volumeSize)
	}
	instanceInfo, err := ec2.GetInstanceType(ctx, &ec2.GetInstanceTypeArgs{InstanceType: instanceType})
	if err != nil {
		return fmt.Errorf("look up memory for %s: %w", instanceType, err)
	}
	if instanceInfo.MemorySize > 16*1024 && volumeSize < 200 {
		volumeSize = 200
	}

	// amiId must be set to a Packer-built novnc-desktop AMI; plain Ubuntu AMIs are not supported.
	amiID := cfg.Get("amiId")
	if amiID == "" {
		return fmt.Errorf("amiId is required: set it to a Packer-built desktopctl AMI (see packer/ubuntu-desktop.pkr.hcl)")
	}

	nestedVirtualization := cfg.Get("nestedVirtualization") == "true"
	marketType := cfg.Get("marketType")
	if marketType == "" {
		marketType = "on-demand"
	}
	spotMaxPrice := cfg.Get("spotMaxPrice")
	amiHibernationVerified := cfg.Get("amiHibernationVerified") == "true"
	workspaceMode := cfg.Get("workspaceMode")
	if workspaceMode == "" {
		workspaceMode = "local"
	}
	workspaceName := cfg.Get("workspaceName")
	workspaceEFSFileSystemID := cfg.Get("workspaceEFSFileSystemId")
	workspaceEFSAccessPointID := cfg.Get("workspaceEFSAccessPointId")
	if workspaceMode == "efs" {
		if workspaceName == "" {
			return fmt.Errorf("workspaceName is required when workspaceMode is efs")
		}
		if workspaceEFSFileSystemID == "" {
			return fmt.Errorf("workspaceEFSFileSystemId is required when workspaceMode is efs")
		}
		if workspaceEFSAccessPointID == "" {
			return fmt.Errorf("workspaceEFSAccessPointId is required when workspaceMode is efs")
		}
	} else if workspaceMode != "local" {
		return fmt.Errorf("workspaceMode must be local or efs")
	}

	// importInstanceId is set by the CLI when the instance was pre-launched via
	// RunInstances with CpuOptions.NestedVirtualization=enabled. Pulumi imports
	// the existing resource instead of creating a new one.
	// TODO: remove this workaround once pulumi-aws exposes NestedVirtualization
	// on InstanceCpuOptionsArgs. Track:
	// https://github.com/pulumi/pulumi-aws/issues — field not yet in v6.83.3;
	// watch for a new minor that adds NestedVirtualization to InstanceCpuOptionsArgs.
	importInstanceID := cfg.Get("importInstanceId")

	hostname := desktopID
	if dnsEnabled {
		hostname = fmt.Sprintf("%s.%s", desktopID, zone)
	}

	// Provisioning logic lives in the CLI so the stack only owns infrastructure.
	// Prefer gzip-compressed base64 user data so large cloud-init payloads stay
	// under EC2's 16 KiB raw user-data limit. Keep raw userData as a fallback
	// for older CLI-created stack configs.
	userDataBase64 := cfg.Get("userDataBase64")
	userData := cfg.Get("userData")
	if userDataBase64 == "" && userData == "" {
		return fmt.Errorf("userData is required: render cloud-init in the desktopctl CLI before updating the stack")
	}

	// Nested virtualization is incompatible with hibernation. For ordinary
	// Spot desktops, also require an AMI that passed a live hibernation test.
	hibernation := !nestedVirtualization
	if marketType == "spot" && !nestedVirtualization {
		// AWS requires Linux instances to have less than 150 GiB of RAM.
		hibernation = amiHibernationVerified && instanceInfo.HibernationSupported && instanceInfo.MemorySize < 150*1024
	}
	securityGroupIDs := pulumi.StringArray{pulumi.String(sgID)}
	if len(allowedPorts) > 0 {
		subnet, err := ec2.LookupSubnet(ctx, &ec2.LookupSubnetArgs{Id: &subnetID})
		if err != nil {
			return fmt.Errorf("look up subnet %s for desktop ports: %w", subnetID, err)
		}
		ingress := make(ec2.SecurityGroupIngressArray, 0, len(allowedPorts))
		for _, port := range allowedPorts {
			ingress = append(ingress, &ec2.SecurityGroupIngressArgs{
				Protocol:    pulumi.String("tcp"),
				FromPort:    pulumi.Int(port),
				ToPort:      pulumi.Int(port),
				CidrBlocks:  pulumi.StringArray{pulumi.String("0.0.0.0/0")},
				Description: pulumi.String("Desktop additional TCP port"),
			})
		}
		portsSG, err := ec2.NewSecurityGroup(ctx, "desktop-ports-"+desktopID, &ec2.SecurityGroupArgs{
			VpcId:       pulumi.String(subnet.VpcId),
			Description: pulumi.String("Additional public TCP ports for " + desktopID),
			Ingress:     ingress,
			Egress:      ec2.SecurityGroupEgressArray{},
			Tags: pulumi.StringMap{
				"managed-by":  pulumi.String("desktopctl"),
				"desktop-id":  pulumi.String(desktopID),
				"environment": pulumi.String(environment),
			},
		})
		if err != nil {
			return fmt.Errorf("create desktop port security group: %w", err)
		}
		securityGroupIDs = append(securityGroupIDs, portsSG.ID())
	}

	instanceTags := pulumi.StringMap{
		"Name":           pulumi.String(hostname),
		"managed-by":     pulumi.String("desktopctl"),
		"desktop-id":     pulumi.String(desktopID),
		"desktop-name":   pulumi.String(desktopName),
		"github-owner":   pulumi.String(githubOwner),
		"environment":    pulumi.String(environment),
		"workspace-mode": pulumi.String(workspaceMode),
		"workspace-name": pulumi.String(workspaceName),
	}
	instanceArgs := &ec2.InstanceArgs{
		Ami:                      pulumi.String(amiID),
		InstanceType:             pulumi.String(instanceType),
		SubnetId:                 pulumi.String(subnetID),
		VpcSecurityGroupIds:      securityGroupIDs,
		IamInstanceProfile:       pulumi.String(instanceProfile),
		UserDataReplaceOnChange:  pulumi.Bool(false),
		AssociatePublicIpAddress: pulumi.Bool(true),
		Hibernation:              pulumi.Bool(hibernation),
		RootBlockDevice: &ec2.InstanceRootBlockDeviceArgs{
			VolumeSize:          pulumi.Int(volumeSize),
			VolumeType:          pulumi.String("gp3"),
			Encrypted:           pulumi.Bool(true),
			DeleteOnTermination: pulumi.Bool(true),
		},
		Tags: instanceTags,
	}
	if tenant := cfg.Get("executionTenant"); tenant != "" {
		if nestedVirtualization || marketType != "on-demand" || workspaceMode != "local" || len(allowedPorts) != 0 {
			return fmt.Errorf("invalid execution instance configuration")
		}
		instanceArgs.MetadataOptions = &ec2.InstanceMetadataOptionsArgs{
			HttpEndpoint: pulumi.String("enabled"), HttpTokens: pulumi.String("required"),
			HttpPutResponseHopLimit: pulumi.Int(1),
		}
		for configKey, tag := range map[string]string{
			"executionTenant": "execution-tenant", "executionLease": "execution-lease",
			"executionGeneration": "execution-generation", "executionWorkspace": "execution-workspace",
			"executionProvisionRun": "execution-provision-run", "executionProfile": "execution-profile",
		} {
			instanceTags[tag] = pulumi.String(cfg.Require(configKey))
		}
	}
	// NestedVirtualization is set at launch time by the CLI via RunInstances with
	// CpuOptions.NestedVirtualization=enabled, because the Pulumi AWS Go SDK does
	// not yet expose the NestedVirtualization field on InstanceCpuOptionsArgs.
	// When importInstanceID is set, Pulumi adopts the pre-launched instance;
	// IgnoreChanges on cpuOptions prevents Pulumi from trying to remove settings
	// it cannot set itself. User data is already supplied at launch; importing it
	// as a new input would make the provider stop and restart the instance, which
	// persistent Spot requests cannot reliably do immediately after launch.
	if sshKeyName != "" {
		instanceArgs.KeyName = pulumi.String(sshKeyName)
	}
	if marketType == "spot" {
		interruptionBehavior := "stop"
		if hibernation {
			interruptionBehavior = "hibernate"
		}
		spotOptions := &ec2.InstanceInstanceMarketOptionsSpotOptionsArgs{
			InstanceInterruptionBehavior: pulumi.String(interruptionBehavior),
			SpotInstanceType:             pulumi.String("persistent"),
		}
		if spotMaxPrice != "" {
			spotOptions.MaxPrice = pulumi.String(spotMaxPrice)
		}
		instanceArgs.InstanceMarketOptions = &ec2.InstanceInstanceMarketOptionsArgs{
			MarketType:  pulumi.String("spot"),
			SpotOptions: spotOptions,
		}
	}
	if userDataBase64 != "" {
		instanceArgs.UserDataBase64 = pulumi.String(userDataBase64)
	} else {
		// The Pulumi AWS provider base64-encodes UserData automatically; pass
		// the raw string to avoid double-encoding.
		instanceArgs.UserData = pulumi.String(userData)
	}

	instanceResourceOpts := []pulumi.ResourceOption{}
	// A failed restore may already have created an instance whose cloud-init
	// failed. Replacing it is required for a retry to execute user data again.
	if cfg.GetBool("replaceInstanceOnRestore") {
		instanceResourceOpts = append(instanceResourceOpts,
			pulumi.ReplaceOnChanges([]string{"userDataBase64"}),
			pulumi.DeleteBeforeReplace(true),
		)
	}
	if importInstanceID != "" {
		instanceResourceOpts = append(instanceResourceOpts,
			pulumi.Import(pulumi.ID(importInstanceID)),
			pulumi.IgnoreChanges([]string{"cpuOptions", "userData", "userDataBase64"}),
		)
	}

	instance, err := ec2.NewInstance(ctx, "desktop-"+desktopID, instanceArgs, instanceResourceOpts...)
	if err != nil {
		return err
	}

	// The agent emits a root-filesystem rollup keyed by logical desktop ID,
	// so replacement instances keep the same alarm and metric identity.
	alarm, err := cloudwatch.NewMetricAlarm(ctx, "desktop-root-disk-"+desktopID, &cloudwatch.MetricAlarmArgs{
		Name:               pulumi.String(fmt.Sprintf("desktopctl-%s-%s-root-disk", environment, desktopID)),
		AlarmDescription:   pulumi.String("Root filesystem is at least 85% used for 5 minutes"),
		Namespace:          pulumi.String("desktopctl"),
		MetricName:         pulumi.String("disk_used_percent"),
		Statistic:          pulumi.String("Average"),
		Period:             pulumi.Int(60),
		EvaluationPeriods:  pulumi.Int(5),
		DatapointsToAlarm:  pulumi.Int(5),
		Threshold:          pulumi.Float64(85),
		ComparisonOperator: pulumi.String("GreaterThanOrEqualToThreshold"),
		TreatMissingData:   pulumi.String("missing"),
		Dimensions: pulumi.StringMap{
			"DesktopId": pulumi.String(desktopID),
			"path":      pulumi.String("/"),
		},
		Tags: pulumi.StringMap{
			"managed-by":   pulumi.String("desktopctl"),
			"desktop-id":   pulumi.String(desktopID),
			"environment":  pulumi.String(environment),
			"desktop-name": pulumi.String(desktopName),
		},
	})
	if err != nil {
		return fmt.Errorf("create root disk alarm: %w", err)
	}

	// --- Route53 record ---
	if dnsEnabled {
		zoneID := cfg.Get("zoneId")
		if zoneID == "" {
			zoneData, err := route53.LookupZone(ctx, &route53.LookupZoneArgs{
				Name: pulumi.StringRef(zone),
			})
			if err != nil {
				return fmt.Errorf("Route53 zone %q not found: %w", zone, err)
			}
			zoneID = zoneData.ZoneId
		}

		if _, err := route53.NewRecord(ctx, "desktop-dns-"+desktopID, &route53.RecordArgs{
			ZoneId: pulumi.String(zoneID),
			Name:   pulumi.String(desktopID),
			Type:   pulumi.String("A"),
			Ttl:    pulumi.Int(60),
			Records: pulumi.StringArray{
				instance.PublicIp,
			},
		}); err != nil {
			return err
		}
	}

	// --- Outputs ---
	ctx.Export("desktopId", pulumi.String(desktopID))
	ctx.Export("instanceId", instance.ID())
	ctx.Export("hostname", pulumi.String(hostname))
	if dnsEnabled {
		ctx.Export("novncUrl", pulumi.Sprintf("https://%s:%d/novnc/vnc.html", hostname, novncHTTPSPort))
		ctx.Export("sshTarget", pulumi.Sprintf("ubuntu@%s", hostname))
	} else {
		ctx.Export("novncUrl", pulumi.String(""))
		ctx.Export("sshTarget", pulumi.String(""))
	}
	ctx.Export("workspacePath", pulumi.String("/workspace"))
	ctx.Export("workspaceMode", pulumi.String(workspaceMode))
	ctx.Export("workspaceName", pulumi.String(workspaceName))
	ctx.Export("workspaceEFSFileSystemId", pulumi.String(workspaceEFSFileSystemID))
	ctx.Export("workspaceEFSAccessPointId", pulumi.String(workspaceEFSAccessPointID))
	ctx.Export("githubOwner", pulumi.String(githubOwner))
	ctx.Export("amiId", pulumi.String(amiID))
	ctx.Export("instanceType", pulumi.String(instanceType))
	ctx.Export("region", pulumi.String(region))
	ctx.Export("marketType", pulumi.String(marketType))
	ctx.Export("rootDiskAlarmArn", alarm.Arn)

	return nil
}

func validateDesktopAllowedPorts(ports []int) ([]int, error) {
	unique := make([]int, 0, len(ports))
	seen := make(map[int]bool, len(ports))
	for _, port := range ports {
		if port < 1 || port > 65535 {
			return nil, fmt.Errorf("allowPorts must contain TCP ports between 1 and 65535, got %d", port)
		}
		if port == 22 {
			return nil, fmt.Errorf("allowPorts cannot include SSH port 22; use operatorCIDR")
		}
		if !seen[port] {
			unique = append(unique, port)
			seen[port] = true
		}
	}
	return unique, nil
}
