# Links to methods this file never calls by name.
class CloseOrder
  def call
    PayWorker.perform_async(1)
    MailJob.perform_later(1)
  end
end

class RushOrder < Order
  def close
    super
  end
end
