package com.agenty.triage.agent.payload;

import com.fasterxml.jackson.databind.ObjectMapper;
import com.fasterxml.jackson.annotation.JsonIgnoreProperties;

@JsonIgnoreProperties(ignoreUnknown = true)
public class JsonDatabind {
	void ObjMap(){
		String json = "{}";
		ObjectMapper obj = new ObjectMapper();

	}
}
