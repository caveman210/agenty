package com.agenty.triage.agent.structs;

public record TriageResult (
		String severity,
		String causeCategory,
		String actionRec,
		double interferenceLatency
		){}
