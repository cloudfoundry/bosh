module Bosh::Director::Models
  class Stemcell < Sequel::Model(Bosh::Director::Config.db)
    many_to_many :deployments
    one_to_many :compiled_packages

    def validate
      validates_presence [:name, :version, :cid]
      validates_unique [:name, :version, :cpi]
      validates_format VALID_ID, [:name, :version]
    end

    def agent_features
      features = JSON.parse(agent_features_json) if agent_features_json
      features || []
    end

    def agent_features=(features)
      self.agent_features_json = features.nil? ? nil : JSON.dump(features)
    end

    def desc
      "#{name}/#{version}"
    end
  end
end
