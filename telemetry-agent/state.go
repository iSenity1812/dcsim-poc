package main

import (
	"log"
	"os"

	pb "github.com/open-telemetry/opamp-go/protobufs"
)

type stateReporter interface {
	AgentDescription() *pb.AgentDescription
	SetAgentDescription(*pb.AgentDescription) error
	SetHealth(*pb.ComponentHealth) error
	SetRemoteConfigStatus(*pb.RemoteConfigStatus) error
}

func resendState(c stateReporter, health *pb.ComponentHealth, status *pb.RemoteConfigStatus) {
	if err := c.SetAgentDescription(c.AgentDescription()); err != nil {
		log.Print(err)
	}
	if health != nil {
		if err := c.SetHealth(health); err != nil {
			log.Print(err)
		}
	}
	if status != nil && len(status.LastRemoteConfigHash) > 0 {
		// opamp-go suppresses identical status updates; transition the local sender
		// through APPLYING to schedule the unchanged final status on reconnection.
		interim := &pb.RemoteConfigStatus{LastRemoteConfigHash: status.LastRemoteConfigHash, Status: pb.RemoteConfigStatuses_RemoteConfigStatuses_APPLYING}
		if err := c.SetRemoteConfigStatus(interim); err != nil {
			log.Print(err)
		}
		if err := c.SetRemoteConfigStatus(status); err != nil {
			log.Print(err)
		}
	}
}
func serviceEnvironment() map[string]string {
	values := map[string]string{}
	for _, key := range []string{"OPAMP_SERVER_URL", "OTLP_GATEWAY_URL", "DC_RACK_ID", "AGENT_MODE", "LHM_URL", "COLLECTOR_PATH", "STATE_DIR", "NODE_HOSTNAME", "NODE_IP", "HOST_NAME", "HOST_IP", "HOST_KIND", "OS_TYPE", "RACK_ID"} {
		if value, ok := os.LookupEnv(key); ok {
			values[key] = value
		}
	}
	return values
}
